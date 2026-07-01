package zllog

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// ============================================================================
// 大小+时间双策略轮转器（参考 Logback SizeAndTimeBasedRollingPolicy）
// ============================================================================

// maxConcurrentCompress 限制异步压缩任务的最大并发数
// 避免高频轮转场景下压缩 goroutine 无限堆积
const maxConcurrentCompress = 1

// sizeAndTimeRollWriter 同时支持按大小和按时间轮转
// - 按大小：由 lumberjack 处理
// - 按时间：零点精确触发
type sizeAndTimeRollWriter struct {
	lj       *lumberjack.Logger
	filename string
	compress bool
	mu       sync.Mutex

	// 当前日期（用于检测跨天）
	currentDate string

	// 优雅关闭相关
	stopCh      chan struct{}  // 关闭信号：close 后通知调度 goroutine 退出
	closed      bool           // 防止重复关闭（由 mu 保护）
	schedulerWg sync.WaitGroup // 跟踪零点调度 goroutine
	compressSem chan struct{}  // 压缩并发信号量（容量 = maxConcurrentCompress）
	compressWg  sync.WaitGroup // 跟踪所有进行中的压缩 goroutine
}

// newSizeAndTimeRollWriter 创建双策略轮转 writer
func newSizeAndTimeRollWriter(lj *lumberjack.Logger, filename string, compress bool) *sizeAndTimeRollWriter {
	w := &sizeAndTimeRollWriter{
		lj:          lj,
		filename:    filename,
		compress:    compress,
		currentDate: time.Now().Format("2006-01-02"),
		stopCh:      make(chan struct{}),
		compressSem: make(chan struct{}, maxConcurrentCompress),
	}

	// 启动后台 goroutine，在零点精确触发轮转
	w.schedulerWg.Add(1)
	go w.runMidnightScheduler()

	return w
}

// Close 停止后台调度 goroutine，等待所有进行中的压缩任务完成，并关闭底层文件句柄
// 多次调用安全（幂等）。建议在程序退出时调用（如 main 中 defer zllog.Close()）。
func (w *sizeAndTimeRollWriter) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()

	// 1. 通知调度 goroutine 退出，并等待其结束
	close(w.stopCh)
	w.schedulerWg.Wait()

	// 2. 等待所有进行中的压缩任务完成，避免压缩未结束就退出导致文件残留
	w.compressWg.Wait()

	// 3. 关闭底层 lumberjack 文件句柄
	return w.lj.Close()
}

// Write 实现 io.Writer 接口
// 按大小轮转由 lumberjack 自动处理，这里只处理跨天检测
func (w *sizeAndTimeRollWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Close 后拒绝写入：防止与 Close 内部的 compressWg.Wait() 产生竞争
	// （否则此处可能触发 rotate → asyncCompress → compressWg.Add，
	//  与 Close 的 Wait 形成 WaitGroup 误用）
	if w.closed {
		return 0, fmt.Errorf("zllog: writer is closed")
	}

	// 检查是否跨天（处理日志写入时刚好跨天的情况）
	today := time.Now().Format("2006-01-02")
	if today != w.currentDate {
		w.rotate(today)
	}

	return w.lj.Write(p)
}

// runMidnightScheduler 零点调度器
// 参考Logback: 精确计算到零点的时间，使用Timer等待
// 通过 select 监听 stopCh 实现优雅退出
func (w *sizeAndTimeRollWriter) runMidnightScheduler() {
	defer w.schedulerWg.Done()
	for {
		// 计算距离下一个零点的精确时间
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
		duration := next.Sub(now)

		// 等待到零点，或收到关闭信号
		timer := time.NewTimer(duration)
		select {
		case <-w.stopCh:
			timer.Stop()
			return
		case <-timer.C:
			// 执行轮转
			w.mu.Lock()
			today := time.Now().Format("2006-01-02")
			if today != w.currentDate {
				w.rotate(today)
			}
			w.mu.Unlock()
		}
	}
}

// rotate 执行轮转
func (w *sizeAndTimeRollWriter) rotate(newDate string) {
	// 1. 关闭当前文件
	w.lj.Close()

	// 2. 重命名当前日志文件
	// 格式: app-20260228.log.gz 或 app-20260228.log
	backupName := w.generateBackupName()
	if _, err := os.Stat(w.filename); err == nil {
		// 文件存在，重命名
		if err := os.Rename(w.filename, backupName); err != nil {
			fmt.Fprintf(os.Stderr, "[zllog] 重命名日志文件失败: %v\n", err)
		} else if w.compress {
			// 异步压缩（受 compressSem 并发上限约束，受 compressWg 跟踪）
			w.asyncCompress(backupName)
		}
	}

	// 3. 更新当前日期
	w.currentDate = newDate

	// 4. lumberjack 会在下次写入时自动创建新文件
}

// asyncCompress 在后台异步压缩备份文件
// - 通过 compressSem 限制压缩任务并发数（避免高频轮转下 goroutine 无限堆积）
// - 通过 compressWg 跟踪任务，供 Close() 等待收敛
// - 若已在关闭流程中（stopCh 已关闭），新任务会被丢弃，避免阻塞 Close
func (w *sizeAndTimeRollWriter) asyncCompress(backupName string) {
	w.compressWg.Add(1)
	go func() {
		defer w.compressWg.Done()
		select {
		case w.compressSem <- struct{}{}:
			defer func() { <-w.compressSem }()
			compressLogFile(backupName)
		case <-w.stopCh:
			// 关闭中：放弃本次压缩，避免 Close 时阻塞在信号量上
		}
	}()
}

// generateBackupName 生成备份文件名
// 格式参考 lumberjack：{service}-2026-02-28T00-00-00.000.log
//
// 注意：无论是否开启压缩，备份名统一以 .log 结尾；真正的 .gz 后缀由
// compressLogFile 压缩成功后产生。此前在 compress=true 时此处预带 .gz，
// 会导致 compressLogFile 走 .gz 分支提前返回，从而从不真正压缩。
func (w *sizeAndTimeRollWriter) generateBackupName() string {
	// 使用昨天的日期（因为是零点轮转），格式与 lumberjack 一致
	yesterday := time.Now().Add(-24 * time.Hour).Format("2006-01-02")
	base := w.filename[:len(w.filename)-4] // 去掉 .log
	return fmt.Sprintf("%s-%sT00-00-00.000.log", base, yesterday)
}

// compressLogFile 将指定日志文件压缩为同名 .gz 文件，压缩成功后删除原文件
func compressLogFile(filename string) {
	src, err := os.Open(filename)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 打开日志文件失败: %v\n", err)
		return
	}
	defer src.Close() // 兜底关闭

	dst, err := os.Create(filename + ".gz")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 创建压缩文件失败: %v\n", err)
		return
	}
	defer dst.Close() // 兜底关闭

	gz := gzip.NewWriter(dst)

	if _, err := io.Copy(gz, src); err != nil {
		_ = gz.Close()
		fmt.Fprintf(os.Stderr, "[zllog] 压缩日志文件失败: %v\n", err)
		return
	}

	// 必须在删除原文件前显式关闭全部句柄：
	// Windows 不允许删除正被进程打开的文件，若依赖 defer 在函数末尾才关闭，
	// os.Remove 会静默失败，导致原文件残留。
	if err := gz.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 关闭压缩写入器失败: %v\n", err)
		return
	}
	if err := dst.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 关闭压缩文件失败: %v\n", err)
		return
	}
	_ = src.Close()

	// 压缩成功，删除原文件
	if err := os.Remove(filename); err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 删除原日志文件失败: %v\n", err)
	}
}
