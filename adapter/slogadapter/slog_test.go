package slogadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/zlxdbj/zllog"
)

const testServiceName = "slogadapter_test"

var testLogDir string

// TestMain 进程级初始化：zllog 是全局单例，只在这里初始化一次。
// 日志写到临时目录，关闭控制台输出与调用位置，便于断言。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "zllog-slogadapter-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create temp log dir failed:", err)
		os.Exit(1)
	}
	testLogDir = dir

	err = zllog.InitLoggerWithConfig(&zllog.LogConfig{
		ServiceName:   testServiceName,
		Env:           "test",
		LogLevel:      "DEBUG",
		LogDir:        dir,
		MaxSize:       10,
		MaxBackups:    1,
		MaxAge:        1,
		EnableConsole: false,
		EnableCaller:  false,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "init zllog failed:", err)
		os.Exit(1)
	}

	code := m.Run()
	_ = zllog.Close()
	os.RemoveAll(dir) // os.Exit 不会执行 defer，清理要放在它之前
	os.Exit(code)
}

// ==================== 测试辅助 ====================

// emitted 是测试里截获的一条日志
type emitted struct {
	level   slog.Level
	module  string
	message string
	err     error
	fields  []zllog.Field
}

// recorder 截获 Handler 交给 emitFunc 的日志
type recorder struct {
	got []emitted
}

func (r *recorder) emit(_ context.Context, level slog.Level, module, message string, err error, fields ...zllog.Field) {
	r.got = append(r.got, emitted{level: level, module: module, message: message, err: err, fields: fields})
}

func newRecorder(module string) (*recorder, *slog.Logger) {
	r := &recorder{}
	return r, slog.New(&Handler{module: module, emit: r.emit})
}

func fieldsByKey(fields []zllog.Field) map[string]interface{} {
	have := map[string]interface{}{}
	for _, f := range fields {
		have[f.Key] = f.Value
	}
	return have
}

// readModuleLines 读取 zllog 写出的日志文件，返回指定 module 的行（按时间顺序）
func readModuleLines(t *testing.T, module string) []map[string]interface{} {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(testLogDir, testServiceName+".log"))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	var lines []map[string]interface{}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line is not JSON: %v (%d bytes)", err, len(l))
		}
		if m["module"] == module {
			lines = append(lines, m)
		}
	}
	return lines
}

// upperValue 是一个实现 slog.LogValuer 的类型
type upperValue struct{ s string }

func (v upperValue) LogValue() slog.Value {
	return slog.StringValue(strings.ToUpper(v.s))
}

// ==================== 级别 ====================

// 级别映射：slog 四个级别，以及介于两档之间的级别
func TestLevelMapping(t *testing.T) {
	for _, tc := range []struct {
		level slog.Level
		want  string
	}{
		{slog.LevelDebug, "debug"},
		{slog.LevelInfo - 1, "debug"},
		{slog.LevelInfo, "info"},
		{slog.LevelWarn - 1, "info"},
		{slog.LevelWarn, "warn"},
		{slog.LevelError - 1, "warn"},
		{slog.LevelError, "error"},
		{slog.LevelError + 4, "error"},
	} {
		if got := levelName(tc.level); got != tc.want {
			t.Errorf("levelName(%d) = %q, want %q", tc.level, got, tc.want)
		}
	}
}

// Enabled 跟随 zllog 的全局日志级别
func TestEnabledFollowsZllogLevel(t *testing.T) {
	prev := zerolog.GlobalLevel()
	defer zerolog.SetGlobalLevel(prev)

	h := New("mcp_sdk")
	zerolog.SetGlobalLevel(zerolog.WarnLevel)
	for _, tc := range []struct {
		level slog.Level
		want  bool
	}{{slog.LevelDebug, false}, {slog.LevelInfo, false}, {slog.LevelWarn, true}, {slog.LevelError, true}} {
		if got := h.Enabled(context.Background(), tc.level); got != tc.want {
			t.Errorf("Enabled(%v) = %v, want %v", tc.level, got, tc.want)
		}
	}
}

// ==================== 记录与字段 ====================

// Handle：级别、module、消息原样转交
func TestHandlePassesRecordIntact(t *testing.T) {
	r, logger := newRecorder("mcp_sdk")
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		logger.Log(context.Background(), level, "msg")
	}
	if len(r.got) != 4 {
		t.Fatalf("expected 4 records, got %d", len(r.got))
	}
	for i, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		if r.got[i].level != level || r.got[i].module != "mcp_sdk" || r.got[i].message != "msg" {
			t.Errorf("record %d not passed through intact: %+v", i, r.got[i])
		}
	}
}

// 字段翻译：各类型 + 组展开 + WithAttrs / WithGroup 前缀 + LogValuer 解析
func TestAttrTranslation(t *testing.T) {
	type point struct{ X, Y int }
	r, logger := newRecorder("mcp_sdk")
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	logger.
		With("service", "mcp", slog.Int("port", 18090)).
		WithGroup("request").
		Info("handled",
			"method", "POST", "path", "/mcp",
			"count", int64(7), "ratio", 0.5, "ok", true, "took", 1500*time.Millisecond, "at", now,
			"raw", []byte("bytes"), "payload", point{1, 2}, "nothing", nil,
			"lv", upperValue{s: "abc"},
			slog.Group("detail", slog.Int("code", 500), slog.Uint64("size", 1024), slog.Group("inner", "retry", false)),
		)

	if len(r.got) != 1 {
		t.Fatalf("expected 1 record, got %d", len(r.got))
	}
	have := fieldsByKey(r.got[0].fields)
	for _, key := range []string{
		"service", "port", "request.method", "request.path", "request.count", "request.ratio",
		"request.ok", "request.took", "request.at", "request.raw", "request.payload",
		"request.nothing", "request.lv", "request.detail.code", "request.detail.size",
		"request.detail.inner.retry",
	} {
		if _, ok := have[key]; !ok {
			t.Errorf("missing field %q; have %v", key, have)
		}
	}
	want := map[string]interface{}{
		"port":                       int64(18090),
		"request.method":             "POST",
		"request.path":               "/mcp",
		"request.count":              int64(7),
		"request.ratio":              float64(0.5),
		"request.ok":                 true,
		"request.took":               1500 * time.Millisecond,
		"request.at":                 now,
		"request.raw":                "bytes",
		"request.payload":            point{1, 2},
		"request.nothing":            nil,
		"request.lv":                 "ABC",
		"request.detail.code":        int64(500),
		"request.detail.size":        uint64(1024),
		"request.detail.inner.retry": false,
	}
	for key, value := range want {
		if have[key] != value {
			t.Errorf("field %q = %#v, want %#v", key, have[key], value)
		}
	}
}

// WithAttrs / WithGroup 返回新 Handler，不修改原 Handler，子 Handler 之间也互不影响
func TestWithAttrsAndWithGroupDoNotMutateParent(t *testing.T) {
	base := New("mcp_sdk")
	first := base.WithAttrs([]slog.Attr{slog.String("a", "1")}).(*Handler)
	base.WithAttrs([]slog.Attr{slog.String("b", "2")}) // 丢弃不用

	if len(base.pre) != 0 || base.group != "" {
		t.Errorf("base handler was mutated: pre=%v group=%q", base.pre, base.group)
	}
	if len(first.pre) != 1 || first.pre[0].Key != "a" {
		t.Errorf("sibling WithAttrs affected an existing child: %v", first.pre)
	}

	child := first.WithGroup("g").WithAttrs([]slog.Attr{slog.String("b", "2")}).(*Handler)
	if child.group != "g" || len(child.pre) != 2 || child.pre[0].Key != "a" || child.pre[1].Key != "g.b" {
		t.Errorf("child handler wrong: group=%q pre=%v", child.group, child.pre)
	}
	if len(first.pre) != 1 || first.group != "" {
		t.Errorf("first handler was mutated by its child: pre=%v group=%q", first.pre, first.group)
	}
	if got := child.WithGroup("h").(*Handler).group; got != "g.h" {
		t.Errorf("nested WithGroup prefix = %q, want %q", got, "g.h")
	}
	// 空参数返回自身，与 slog 的约定一致
	if base.WithAttrs(nil) != slog.Handler(base) || base.WithGroup("") != slog.Handler(base) {
		t.Error("WithAttrs(nil) / WithGroup(\"\") should return the handler itself")
	}
}

// ==================== 错误属性 ====================

// 错误属性在任何级别都不能丢：
//   - ERROR 级别：键名为 err / error 的第一个错误作为主错误（zllog 记到 error 字段），其余错误保留为字符串字段
//   - 其他级别：zllog 没有 err 参数，所有错误都作为字符串字段保留，键名不变
func TestErrorAttrsAreNeverDropped(t *testing.T) {
	r, logger := newRecorder("mcp_sdk")
	boom := errors.New("boom")
	cause := errors.New("root cause")

	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn} {
		r.got = nil
		logger.Log(context.Background(), level, "failed", "err", boom, "cause", cause)
		if len(r.got) != 1 {
			t.Fatalf("level %v: expected 1 record, got %d", level, len(r.got))
		}
		if r.got[0].err != nil {
			t.Errorf("level %v: only ERROR level has an error argument, got %v", level, r.got[0].err)
		}
		have := fieldsByKey(r.got[0].fields)
		if have["err"] != "boom" || have["cause"] != "root cause" {
			t.Errorf("level %v: error attrs lost; fields = %v", level, have)
		}
	}

	// ERROR：第一个 err / error 键名的错误是主错误；第二个与 cause 都保留，键名不变
	r.got = nil
	second := errors.New("second")
	logger.Error("failed", "err", boom, "error", second, "cause", cause)
	if len(r.got) != 1 {
		t.Fatalf("expected 1 record, got %d", len(r.got))
	}
	if !errors.Is(r.got[0].err, boom) {
		t.Errorf("primary err = %v, want boom", r.got[0].err)
	}
	have := fieldsByKey(r.got[0].fields)
	if _, ok := have["err"]; ok {
		t.Errorf(`"err" should be lifted into the error argument, not emitted as a field; have %v`, have)
	}
	if have["error"] != "second" || have["cause"] != "root cause" {
		t.Errorf("remaining errors should stay as string fields; have %v", have)
	}

	// 分组里的 request.err 同样算主错误；WithAttrs 带进来的错误也一样
	r.got = nil
	logger.WithGroup("request").Error("failed", "err", boom)
	if len(r.got) != 1 || !errors.Is(r.got[0].err, boom) {
		t.Errorf("grouped err should be lifted too: %+v", r.got)
	}
	r.got = nil
	logger.With("error", boom).Error("failed")
	if len(r.got) != 1 || !errors.Is(r.got[0].err, boom) {
		t.Errorf("err from WithAttrs should be lifted too: %+v", r.got)
	}
	// 同一个 handler 在 WARN 级别下，WithAttrs 带进来的错误只是普通字段，不能丢
	r.got = nil
	logger.With("error", boom).Warn("degraded")
	if len(r.got) != 1 || r.got[0].err != nil || fieldsByKey(r.got[0].fields)["error"] != "boom" {
		t.Errorf("WithAttrs err at WARN level must stay a plain field: %+v", r.got)
	}

	// ERROR 级别但没有约定键名的错误：不当作主错误
	r.got = nil
	logger.Error("failed", "cause", cause)
	if len(r.got) != 1 || r.got[0].err != nil || fieldsByKey(r.got[0].fields)["cause"] != "root cause" {
		t.Errorf("non-err key must not be lifted: %+v", r.got)
	}
}

// ==================== 落盘 ====================

// 经过真实的 zllog 落到日志文件：与业务日志同一个文件、同一套字段（级别、module、trace_id、错误）
func TestLogsAreWrittenByZllog(t *testing.T) {
	logger := slog.New(New("third_party"))
	logger.Info("plain message", "attempt", 1)
	logger.Warn("upstream write failed", "err", errors.New("broken pipe"), "retry", 2)
	logger.Error("upstream rejected", "err", errors.New("boom"), "cause", errors.New("timeout"))

	lines := readModuleLines(t, "third_party")
	if len(lines) != 3 {
		t.Fatalf("expected 3 log lines, got %d", len(lines))
	}
	info, warn, failure := lines[0], lines[1], lines[2]

	for i, line := range lines {
		if line["service"] != testServiceName {
			t.Errorf("line %d: service = %v, want %q", i, line["service"], testServiceName)
		}
		if tid, _ := line["trace_id"].(string); len(tid) != 32 {
			t.Errorf("line %d: trace_id = %v, want 32 hex chars", i, line["trace_id"])
		}
	}
	if info["level"] != "info" || info["message"] != "plain message" || info["attempt"] != float64(1) {
		t.Errorf("INFO line wrong: %v", info)
	}
	if warn["level"] != "warn" || warn["err"] != "broken pipe" || warn["retry"] != float64(2) {
		t.Errorf("WARN line lost its error attr: %v", warn)
	}
	if _, ok := warn["error"]; ok {
		t.Errorf("WARN line should not have an `error` field: %v", warn)
	}
	if failure["level"] != "error" || failure["error"] != "boom" || failure["cause"] != "timeout" {
		t.Errorf("ERROR line wrong: %v", failure)
	}
	if _, ok := failure["err"]; ok {
		t.Errorf("ERROR line should carry the primary error as `error`, not `err`: %v", failure)
	}
}

// 上下文里有 trace_id 时，经适配器转入的日志带同一个 trace_id（派生出的 handler 也一样）
func TestTraceIDFromContext(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	zllog.RegisterTraceIDProvider(staticTraceIDProvider{id: traceID})
	defer zllog.RegisterTraceIDProvider(nil)

	logger := slog.New(New("traced").WithAttrs([]slog.Attr{slog.String("k", "v")})).WithGroup("g")
	logger.Info("in trace", "a", 1)

	lines := readModuleLines(t, "traced")
	if len(lines) != 1 {
		t.Fatalf("expected 1 log line, got %d", len(lines))
	}
	if lines[0]["trace_id"] != traceID {
		t.Errorf("trace_id = %v, want %s", lines[0]["trace_id"], traceID)
	}
	if lines[0]["g.a"] != float64(1) || lines[0]["k"] != "v" {
		t.Errorf("derived handler lost its attrs: %v", lines[0])
	}
}

type staticTraceIDProvider struct{ id string }

func (p staticTraceIDProvider) GetTraceID(context.Context) string { return p.id }
func (p staticTraceIDProvider) Name() string                      { return "static" }

// 用 SetLogger 换成自定义 Logger 实现后，适配器转来的日志同样交给它，不会被绕过
func TestCustomLoggerReceivesBridgedLogs(t *testing.T) {
	spy := &spyLogger{}
	zllog.SetLogger(spy)
	defer zllog.SetLogger(nil)

	logger := slog.New(New("third_party"))
	logger.Debug("d")
	logger.Info("i")
	logger.Warn("w")
	logger.Error("e", "err", errors.New("boom"))

	want := []string{"debug third_party d", "info third_party i", "warn third_party w", "error third_party e boom"}
	if strings.Join(spy.calls, " | ") != strings.Join(want, " | ") {
		t.Errorf("custom logger received:\n  %v\nwant:\n  %v", spy.calls, want)
	}
}

// 同一个 logger 被多个 goroutine 同时使用是安全的（配合 -race 运行）
func TestConcurrentUse(t *testing.T) {
	logger := slog.New(New("concurrent"))

	const workers, each = 8, 50
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			l := logger.With("worker", i).WithGroup("job")
			for j := 0; j < each; j++ {
				l.Info("tick", "seq", j, slog.Group("meta", "i", i))
			}
		}(i)
	}
	wg.Wait()

	lines := readModuleLines(t, "concurrent")
	if len(lines) != workers*each {
		t.Fatalf("got %d log lines, want %d", len(lines), workers*each)
	}
	for _, line := range lines {
		if line["job.seq"] == nil || line["job.meta.i"] == nil || line["worker"] == nil {
			t.Fatalf("a line lost its fields: %v", line)
		}
	}
}

// spyLogger 记录四个基础级别日志的 Logger 实现（其余方法空实现）
type spyLogger struct {
	calls []string
}

func (s *spyLogger) record(level, module, message string, err error, fields ...zllog.Field) {
	call := level + " " + module + " " + message
	if err != nil {
		call += " " + err.Error()
	}
	s.calls = append(s.calls, call)
}

func (s *spyLogger) Debug(_ context.Context, module, message string, fields ...zllog.Field) {
	s.record("debug", module, message, nil, fields...)
}
func (s *spyLogger) Info(_ context.Context, module, message string, fields ...zllog.Field) {
	s.record("info", module, message, nil, fields...)
}
func (s *spyLogger) Warn(_ context.Context, module, message string, fields ...zllog.Field) {
	s.record("warn", module, message, nil, fields...)
}
func (s *spyLogger) Error(_ context.Context, module, message string, err error, fields ...zllog.Field) {
	s.record("error", module, message, err, fields...)
}
func (s *spyLogger) ErrorWithCode(_ context.Context, module, message, errorCode string, err error, fields ...zllog.Field) {
	s.record("error_code", module, message, err, fields...)
}
func (s *spyLogger) Fatal(_ context.Context, module, message string, err error, fields ...zllog.Field) {
	s.record("fatal", module, message, err, fields...)
}
func (s *spyLogger) InfoWithRequest(_ context.Context, module, message, requestID string, costMs int64, fields ...zllog.Field) {
	s.record("info_request", module, message, nil, fields...)
}
func (s *spyLogger) ErrorWithRequest(_ context.Context, module, message, requestID string, err error, costMs int64, fields ...zllog.Field) {
	s.record("error_request", module, message, err, fields...)
}
func (s *spyLogger) Debugf(_ context.Context, module, format string, args ...interface{}) {
	s.record("debugf", module, fmt.Sprintf(format, args...), nil)
}
func (s *spyLogger) Infof(_ context.Context, module, format string, args ...interface{}) {
	s.record("infof", module, fmt.Sprintf(format, args...), nil)
}
func (s *spyLogger) Warnf(_ context.Context, module, format string, args ...interface{}) {
	s.record("warnf", module, fmt.Sprintf(format, args...), nil)
}
func (s *spyLogger) Errorf(_ context.Context, module, format string, err error, args ...interface{}) {
	s.record("errorf", module, fmt.Sprintf(format, args...), err)
}
func (s *spyLogger) ErrorWithCodef(_ context.Context, module, format, errorCode string, err error, args ...interface{}) {
	s.record("error_codef", module, fmt.Sprintf(format, args...), err)
}
func (s *spyLogger) Fatalf(_ context.Context, module, format string, err error, args ...interface{}) {
	s.record("fatalf", module, fmt.Sprintf(format, args...), err)
}
func (s *spyLogger) InfoWithRequestf(_ context.Context, module, format, requestID string, costMs int64, args ...interface{}) {
	s.record("info_requestf", module, fmt.Sprintf(format, args...), nil)
}
func (s *spyLogger) ErrorWithRequestf(_ context.Context, module, format, requestID string, err error, costMs int64, args ...interface{}) {
	s.record("error_requestf", module, fmt.Sprintf(format, args...), err)
}
