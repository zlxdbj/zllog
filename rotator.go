package zllog

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// ============================================================================
// 大小+时间双策略轮转器（参考 Logback SizeAndTimeBasedRollingPolicy）
// ============================================================================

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
}

// newSizeAndTimeRollWriter 创建双策略轮转 writer
func newSizeAndTimeRollWriter(lj *lumberjack.Logger, filename string, compress bool) *sizeAndTimeRollWriter {
	w := &sizeAndTimeRollWriter{
		lj:          lj,
		filename:    filename,
		compress:    compress,
		currentDate: time.Now().Format("2006-01-02"),
	}

	// 启动后台 goroutine，在零点精确触发轮转
	go w.runMidnightScheduler()

	return w
}

// Write 实现 io.Writer 接口
// 按大小轮转由 lumberjack 自动处理，这里只处理跨天检测
func (w *sizeAndTimeRollWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// 检查是否跨天（处理日志写入时刚好跨天的情况）
	today := time.Now().Format("2006-01-02")
	if today != w.currentDate {
		w.rotate(today)
	}

	return w.lj.Write(p)
}

// runMidnightScheduler 零点调度器
// 参考Logback: 精确计算到零点的时间，使用Timer等待
func (w *sizeAndTimeRollWriter) runMidnightScheduler() {
	for {
		// 计算距离下一个零点的精确时间
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
		duration := next.Sub(now)

		// 等待到零点
		timer := time.NewTimer(duration)
		<-timer.C

		// 执行轮转
		w.mu.Lock()
		today := time.Now().Format("2006-01-02")
		if today != w.currentDate {
			w.rotate(today)
		}
		w.mu.Unlock()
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
			// 异步压缩
			go compressLogFile(backupName)
		}
	}

	// 3. 更新当前日期
	w.currentDate = newDate

	// 4. lumberjack 会在下次写入时自动创建新文件
}

// generateBackupName 生成备份文件名
// 格式与 lumberjack 保持一致：{service}-2026-02-28T00-00-00.000.log.gz
func (w *sizeAndTimeRollWriter) generateBackupName() string {
	// 使用昨天的日期（因为是零点轮转），格式与 lumberjack 一致
	yesterday := time.Now().Add(-24 * time.Hour).Format("2006-01-02")
	base := w.filename[:len(w.filename)-4] // 去掉 .log
	if w.compress {
		return fmt.Sprintf("%s-%sT00-00-00.000.log.gz", base, yesterday)
	}
	return fmt.Sprintf("%s-%sT00-00-00.000.log", base, yesterday)
}

// compressLogFile 压缩日志文件
func compressLogFile(filename string) {
	// 如果已经是 .gz 文件，跳过
	if strings.HasSuffix(filename, ".gz") {
		// 需要压缩的是去掉 .gz 的文件
		// 但我们的命名已经包含了 .gz，所以实际文件是去掉 .gz 的
		srcFile := strings.TrimSuffix(filename, ".gz")
		if _, err := os.Stat(srcFile); os.IsNotExist(err) {
			// 源文件不存在，说明命名有问题，直接返回
			return
		}
		filename = srcFile
	}

	src, err := os.Open(filename)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 打开日志文件失败: %v\n", err)
		return
	}
	defer src.Close()

	dst, err := os.Create(filename + ".gz")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 创建压缩文件失败: %v\n", err)
		return
	}
	defer dst.Close()

	gz := gzip.NewWriter(dst)
	defer gz.Close()

	if _, err := io.Copy(gz, src); err != nil {
		fmt.Fprintf(os.Stderr, "[zllog] 压缩日志文件失败: %v\n", err)
		return
	}

	// 压缩成功，删除原文件
	os.Remove(filename)
}
