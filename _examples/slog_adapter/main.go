package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/zlxdbj/zllog"
	"github.com/zlxdbj/zllog/adapter/slogadapter"
)

// thirdPartyLib 模拟一个只接受 *slog.Logger 的第三方库
// （slog 是标准库的日志接口，第三方库不可能依赖 zllog）
type thirdPartyLib struct {
	logger *slog.Logger
}

func (l *thirdPartyLib) DoWork() {
	l.logger.Info("handling request",
		"method", "POST",
		"path", "/v1/tools",
		slog.Group("peer", "addr", "10.0.0.8:5123"),
	)
	l.logger.Warn("retrying", "attempt", 2, "err", errors.New("connection reset by peer"))
}

func main() {
	// 初始化日志系统
	config := &zllog.LogConfig{
		ServiceName:       "slog_example",
		Env:               "dev",
		LogLevel:          "DEBUG",
		LogDir:            "./logs",
		MaxSize:           100,
		MaxBackups:        10,
		MaxAge:            30,
		Compress:          true,
		EnableDailyRoll:   true,
		EnableConsole:     true,
		ConsoleJSONFormat: false, // 控制台使用彩色文本
		EnableCaller:      true,  // 启用调用位置信息
	}

	if err := zllog.InitLoggerWithConfig(config); err != nil {
		panic(err)
	}
	defer func() { _ = zllog.Close() }()

	ctx := context.Background()

	fmt.Println("\n=== slog 适配器示例 ===\n")

	// ========================================================================
	// 1. 业务代码照常直接用 zllog
	// ========================================================================

	fmt.Println("1. 业务代码的日志")
	zllog.Info(ctx, "main", "服务启动完成", zllog.Int("port", 8080))

	// ========================================================================
	// 2. 第三方库只会用 slog：给它一个“插头是 slog、出口是 zllog”的 logger
	//    "third_party_lib" 即日志里的 module，用来区分来源
	// ========================================================================

	fmt.Println("\n2. 第三方库的日志")
	lib := &thirdPartyLib{logger: slog.New(slogadapter.New("third_party_lib"))}
	lib.DoWork()

	// 两条日志格式一致（都带 service / trace_id / module），落在同一个文件 logs/slog_example.log
	fmt.Println("\n以上日志均已写入 logs/slog_example.log")
}
