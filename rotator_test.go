package zllog

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// newTestWriter 构造一个用于测试的双策略 writer，使用临时目录
func newTestWriter(t *testing.T, compress bool) *sizeAndTimeRollWriter {
	t.Helper()
	dir := t.TempDir()
	filename := filepath.Join(dir, "test.log")
	lj := &lumberjack.Logger{
		Filename:   filename,
		MaxSize:    1,
		MaxBackups: 5,
		MaxAge:     1,
		Compress:   compress,
		LocalTime:  true,
	}
	return newSizeAndTimeRollWriter(lj, filename, compress)
}

// TestCloseStopsScheduler 验证 Close 能让调度 goroutine 收敛并关闭文件句柄，且重复 Close 幂等
//
// 验证原理：Close 内部会 schedulerWg.Wait() 等待调度 goroutine 退出。
// 若调度 goroutine 未退出，Close 将永久阻塞 → 用超时检测即可证明 goroutine 已收敛。
func TestCloseStopsScheduler(t *testing.T) {
	w := newTestWriter(t, false)
	if w.closed {
		t.Fatal("新构造的 writer closed 应为 false")
	}

	// 写入一条日志，确保 writer 可用
	if _, err := w.Write([]byte("hello\n")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	// Close 必须在有限时间内返回（证明调度 goroutine 已退出，wg 收敛）
	done := make(chan struct{})
	go func() {
		_ = w.Close()
		close(done)
	}()
	select {
	case <-done:
		// 预期：Close 正常返回
	case <-time.After(3 * time.Second):
		t.Fatal("Close 超时，调度 goroutine 未退出（schedulerWg 未收敛）")
	}

	// 契约校验：closed 置位、stopCh 已关闭
	if !w.closed {
		t.Fatal("Close 后 closed 标志未置位")
	}
	select {
	case <-w.stopCh:
		// 预期：stopCh 已关闭，可读
	default:
		t.Fatal("Close 后 stopCh 未关闭")
	}

	// 重复 Close 应幂等，不 panic、不报错
	if err := w.Close(); err != nil {
		t.Fatalf("重复 Close 返回错误: %v", err)
	}
}

// TestCompressWaitGroupConverges 验证高频并发轮转下压缩 goroutine 不会无限堆积：
// 并发触发多次 asyncCompress 后，Close 必须在有限时间内返回（compressWg 能收敛，不死锁）。
func TestCompressWaitGroupConverges(t *testing.T) {
	w := newTestWriter(t, true)
	// 预创建若干可被压缩的"备份文件"，使 compressLogFile 有实际工作
	dir := filepath.Dir(w.filename)
	names := make([]string, 8)
	for i := 0; i < 8; i++ {
		name := filepath.Join(dir, "backup-"+string(rune('a'+i))+".log")
		// 写入可压缩内容（重复字节，gzip 压缩比高，耗时可控）
		if err := os.WriteFile(name, make([]byte, 4096), 0644); err != nil {
			t.Fatalf("写入临时文件失败: %v", err)
		}
		names[i] = name
	}

	// 并发模拟多次轮转触发压缩（compressSem 容量为 1，任务会排队）
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			w.asyncCompress(name)
		}(names[i])
	}
	wg.Wait()

	// Close 必须在所有压缩任务完成后返回（不会被卡住）
	done := make(chan error, 1)
	go func() { done <- w.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close 返回错误: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close 超时，compressWg 未收敛")
	}
}

// TestWriteAfterCloseReturnsError 验证 Close 后再 Write 返回错误（而非触发 WaitGroup 误用或 panic）
func TestWriteAfterCloseReturnsError(t *testing.T) {
	w := newTestWriter(t, false)
	if err := w.Close(); err != nil {
		t.Fatalf("Close 返回错误: %v", err)
	}
	if _, err := w.Write([]byte("after close\n")); err == nil {
		t.Fatal("Close 后 Write 应返回错误")
	}
}

// TestConcurrentWriteAndCloseNoPanic 验证并发写入与 Close 同时进行不会 panic
// 回归保护：修复前可能因 compressWg 的 Add/Wait 竞争触发 sync.WaitGroup panic
func TestConcurrentWriteAndCloseNoPanic(t *testing.T) {
	w := newTestWriter(t, false)

	var wg sync.WaitGroup
	// 多个 goroutine 持续写入
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, _ = w.Write([]byte("concurrent-write\n"))
			}
		}()
	}
	// 同时触发 Close（与上面的写入并发）
	closeDone := make(chan struct{})
	go func() {
		_ = w.Close()
		close(closeDone)
	}()

	wg.Wait()
	select {
	case <-closeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("并发 Close 超时")
	}
}

// TestCompressLogFileMissingNoPanic 验证源文件不存在时 compressLogFile 优雅返回而非 panic
// 回归保护：曾误将 defer src.Close() 提前到 err 检查之前，
// 导致 os.Open 失败时 close(nil) 触发 nil 解引用 panic（异步 goroutine 中 panic 会 crash 整个进程）
func TestCompressLogFileMissingNoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("compressLogFile 对缺失文件发生 panic: %v", r)
		}
	}()
	// 文件不存在 → os.Open 失败分支：应打印日志并优雅返回，绝不 panic
	compressLogFile(filepath.Join(t.TempDir(), "not-exist.log"))
}

// TestCompressLogFileActuallyCompresses 直接验证 compressLogFile 能把 .log 正确压缩为 .log.gz，
// 且解压后内容与原文一致（compressLogFile 压缩逻辑本身的正确性）
func TestCompressLogFileActuallyCompresses(t *testing.T) {
	dir := t.TempDir()
	srcName := filepath.Join(dir, "app-2026-06-30T00-00-00.000.log")
	original := []byte("line1\nline2\n测试日志内容需被完整保留\n")
	if err := os.WriteFile(srcName, original, 0644); err != nil {
		t.Fatalf("写入源文件失败: %v", err)
	}

	compressLogFile(srcName)

	// 1. 原文件应被删除
	if _, err := os.Stat(srcName); !os.IsNotExist(err) {
		t.Fatalf("压缩后原文件应被删除，但仍存在: %v", err)
	}

	// 2. 应生成 .log.gz，且为合法 gzip
	f, err := os.Open(srcName + ".gz")
	if err != nil {
		t.Fatalf("未生成压缩文件: %v", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("生成的文件不是合法 gzip: %v", err)
	}
	decompressed, err := io.ReadAll(gz)
	gz.Close()
	if err != nil {
		t.Fatalf("解压读取失败: %v", err)
	}

	// 3. 解压内容应与原文一致
	if string(decompressed) != string(original) {
		t.Fatalf("解压内容与原文不一致:\ngot:  %q\nwant: %q", decompressed, original)
	}
}

// TestRotateWithCompressProducesGzip 端到端验证：compress=true 时 rotate 应产生真正压缩的 .log.gz
// 回归保护 P1：修复前 generateBackupName 预带 .gz 后缀，导致 compressLogFile 提前返回，
// 备份文件名为 .log.gz 但内容未真正压缩（gzip.NewReader 会失败）。
func TestRotateWithCompressProducesGzip(t *testing.T) {
	w := newTestWriter(t, true) // compress=true
	content := []byte("这是将要被轮转压缩的日志内容\n")
	if err := os.WriteFile(w.filename, content, 0644); err != nil {
		t.Fatalf("写入当前日志文件失败: %v", err)
	}

	// 手动触发轮转（包内可直接调用 rotate）
	w.rotate("2099-12-31")

	// 等待异步压缩完成
	done := make(chan struct{})
	go func() { w.compressWg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("压缩任务未在超时内收敛")
	}

	// rotate 后应存在真正压缩的 .log.gz
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(w.filename), "*.log.gz"))
	if err != nil {
		t.Fatalf("Glob 失败: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("rotate 后未生成任何 .log.gz 文件，压缩未执行")
	}

	// 验证匹配项是合法 gzip 且内容正确（修复前这里会因"名为.gz实则纯文本"而失败）
	f, err := os.Open(matches[0])
	if err != nil {
		t.Fatalf("打开压缩文件失败: %v", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("备份文件 %s 不是合法 gzip（这正是 P1 症状：名为 .gz 但未真正压缩）: %v", matches[0], err)
	}
	decompressed, err := io.ReadAll(gz)
	gz.Close()
	if err != nil {
		t.Fatalf("解压失败: %v", err)
	}
	if string(decompressed) != string(content) {
		t.Fatalf("解压内容与原文不一致:\ngot:  %q\nwant: %q", decompressed, content)
	}
}
