package zllog

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// MockLogger 用于测试的 Mock 实现
type MockLogger struct {
	mu        sync.Mutex
	calls     []string
	lastLevel string
}

func (m *MockLogger) Debug(ctx context.Context, module, message string, fields ...Field) {
	m.record("DEBUG", module, message)
}

func (m *MockLogger) Info(ctx context.Context, module, message string, fields ...Field) {
	m.record("INFO", module, message)
}

func (m *MockLogger) Warn(ctx context.Context, module, message string, fields ...Field) {
	m.record("WARN", module, message)
}

func (m *MockLogger) Error(ctx context.Context, module, message string, err error, fields ...Field) {
	m.record("ERROR", module, message)
}

func (m *MockLogger) ErrorWithCode(ctx context.Context, module, message, errorCode string, err error, fields ...Field) {
	m.record("ERROR_CODE", module, message)
}

func (m *MockLogger) Fatal(ctx context.Context, module, message string, err error, fields ...Field) {
	m.record("FATAL", module, message)
	os.Exit(0) // 测试中不真正退出
}

func (m *MockLogger) InfoWithRequest(ctx context.Context, module, message, requestID string, costMs int64, fields ...Field) {
	m.record("INFO_REQUEST", module, message)
}

func (m *MockLogger) ErrorWithRequest(ctx context.Context, module, message, requestID string, err error, costMs int64, fields ...Field) {
	m.record("ERROR_REQUEST", module, message)
}

// 格式化日志方法
func (m *MockLogger) Debugf(ctx context.Context, module, format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("DEBUGF", module, message)
}

func (m *MockLogger) Infof(ctx context.Context, module, format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("INFOF", module, message)
}

func (m *MockLogger) Warnf(ctx context.Context, module, format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("WARNF", module, message)
}

func (m *MockLogger) Errorf(ctx context.Context, module, format string, err error, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("ERRORF", module, message)
}

func (m *MockLogger) ErrorWithCodef(ctx context.Context, module, format string, errorCode string, err error, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("ERROR_CODEF", module, message)
}

func (m *MockLogger) Fatalf(ctx context.Context, module, format string, err error, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("FATALF", module, message)
	os.Exit(0) // 测试中不真正退出
}

func (m *MockLogger) InfoWithRequestf(ctx context.Context, module, format string, requestID string, costMs int64, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("INFO_REQUESTF", module, message)
}

func (m *MockLogger) ErrorWithRequestf(ctx context.Context, module, format string, requestID string, err error, costMs int64, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	m.record("ERROR_REQUESTF", module, message)
}

func (m *MockLogger) record(level, module, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, fmt.Sprintf("[%s] %s: %s", level, module, message))
	m.lastLevel = level
}

func (m *MockLogger) getCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *MockLogger) getLastCall() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return ""
	}
	return m.calls[len(m.calls)-1]
}

// TestLoggerInterface 测试 Logger 接口
func TestLoggerInterface(t *testing.T) {
	// 保存原始的 logger
	originalLogger := globalLoggerImpl
	defer func() {
		globalLoggerImpl = originalLogger
	}()

	// 创建 mock logger
	mock := &MockLogger{}
	SetLogger(mock)

	ctx := context.Background()

	// 测试 Debug
	Debug(ctx, "test", "debug message")
	if mock.getLastCall() != "[DEBUG] test: debug message" {
		t.Errorf("Debug call failed: %s", mock.getLastCall())
	}

	// 测试 Info
	Info(ctx, "test", "info message")
	if mock.getLastCall() != "[INFO] test: info message" {
		t.Errorf("Info call failed: %s", mock.getLastCall())
	}

	// 测试 Warn
	Warn(ctx, "test", "warn message")
	if mock.getLastCall() != "[WARN] test: warn message" {
		t.Errorf("Warn call failed: %s", mock.getLastCall())
	}

	// 测试 Error
	Error(ctx, "test", "error message", fmt.Errorf("test error"))
	if mock.getLastCall() != "[ERROR] test: error message" {
		t.Errorf("Error call failed: %s", mock.getLastCall())
	}

	// 测试 ErrorWithCode
	ErrorWithCode(ctx, "test", "error with code", "E001", fmt.Errorf("test error"))
	if mock.getLastCall() != "[ERROR_CODE] test: error with code" {
		t.Errorf("ErrorWithCode call failed: %s", mock.getLastCall())
	}

	// 测试 InfoWithRequest
	InfoWithRequest(ctx, "test", "info with request", "req-123", 100)
	if mock.getLastCall() != "[INFO_REQUEST] test: info with request" {
		t.Errorf("InfoWithRequest call failed: %s", mock.getLastCall())
	}

	// 测试 ErrorWithRequest
	ErrorWithRequest(ctx, "test", "error with request", "req-123", fmt.Errorf("test error"), 100)
	if mock.getLastCall() != "[ERROR_REQUEST] test: error with request" {
		t.Errorf("ErrorWithRequest call failed: %s", mock.getLastCall())
	}

	// 验证调用次数
	expectedCalls := 7
	if mock.getCallCount() != expectedCalls {
		t.Errorf("Expected %d calls, got %d", expectedCalls, mock.getCallCount())
	}
}

// TestSetLogger 测试 SetLogger 和 GetLogger
func TestSetLogger(t *testing.T) {
	// 保存原始的 logger
	originalLogger := globalLoggerImpl
	defer func() {
		globalLoggerImpl = originalLogger
	}()

	mock := &MockLogger{}
	SetLogger(mock)

	// 验证 GetLogger 返回正确的实现
	retrieved := GetLogger()
	// 由于接口比较需要比较实际类型，我们通过调用来验证
	retrieved.Info(context.Background(), "test", "test message")
	if mock.getLastCall() != "[INFO] test: test message" {
		t.Error("GetLogger did not return the set logger")
	}
}

// TestZerologLogger 测试默认的 ZerologLogger 实现
func TestZerologLogger(t *testing.T) {
	// 需要先初始化 logger
	if err := InitLoggerWithConfig(DefaultConfig("test")); err != nil {
		t.Fatalf("Failed to init logger: %v", err)
	}

	ctx := context.Background()

	// 这些测试只验证不会 panic，实际输出到文件/控制台
	Info(ctx, "test", "info message")
	Debug(ctx, "test", "debug message")
	Warn(ctx, "test", "warn message")
}

// TestGetLoggerCachesDefaultImpl 验证未初始化时 getLogger 懒加载并缓存默认实现：
// 多次调用（含并发）必须返回同一个实例，而非每次新建短命对象（回归 #3）
func TestGetLoggerCachesDefaultImpl(t *testing.T) {
	// 保存并还原全局状态，避免影响其他测试
	// 注意：sync.Once 含 noCopy 不可复制，无法保存还原；测试结束时无需还原它
	// （其他测试要么走 InitLogger/SetLogger 设置 globalLoggerImpl，不依赖 Once 状态）
	origGlobal := globalLoggerImpl
	origDefault := defaultLoggerImpl
	defer func() {
		globalLoggerImpl = origGlobal
		defaultLoggerImpl = origDefault
	}()

	// 模拟"未调用 InitLogger/SetLogger"的场景
	globalLoggerImpl = nil
	defaultLoggerImpl = nil
	defaultLoggerImplOnce = sync.Once{}

	first := getLogger()
	if first == nil {
		t.Fatal("getLogger 返回 nil")
	}

	// 串行多次调用必须返回同一实例
	for i := 0; i < 10; i++ {
		if getLogger() != first {
			t.Fatal("getLogger 未缓存，多次调用返回了不同实例")
		}
	}

	// 并发调用也必须返回同一实例
	const n = 50
	results := make([]Logger, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = getLogger()
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if results[i] != first {
			t.Fatal("并发调用 getLogger 返回了不同实例，sync.Once 缓存失效")
		}
	}
}

// TestConcurrentGetSetLoggerNoPanic 验证并发读写 globalLoggerImpl 不会 panic 或死锁
// 回归保护 P2：修复前 SetLogger 与 getLogger 并发（无锁）存在 data race
// 注：完整 data race 检测需在支持 cgo 的环境运行 `go test -race`
func TestConcurrentGetSetLoggerNoPanic(t *testing.T) {
	origGlobal := globalLoggerImpl
	defer func() {
		loggerImplMu.Lock()
		globalLoggerImpl = origGlobal
		loggerImplMu.Unlock()
	}()

	mock := &MockLogger{}
	SetLogger(mock)
	ctx := context.Background()

	var wg sync.WaitGroup
	// 一组 goroutine 持续打日志（getLogger 读路径）
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 300; j++ {
				Info(ctx, "test", "concurrent log")
			}
		}()
	}
	// 一组 goroutine 持续 GetLogger/SetLogger（读+写路径）
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 300; j++ {
				_ = GetLogger()
				SetLogger(mock)
			}
		}()
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("并发读写 globalLoggerImpl 超时，疑似死锁")
	}
}

// TestCloseConcurrentSafe 验证包级 Close 在并发/重复调用下安全（不 panic、不卡死）
// 回归保护 P3-1：修复前并发 Close 对 fileWriter 读写无同步存在 data race
func TestCloseConcurrentSafe(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = Close() // 无论 fileWriter 是否为 nil、是否已关闭，都应安全返回
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("并发 Close 超时，疑似死锁")
	}
}
