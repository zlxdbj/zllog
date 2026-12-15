// Package slogadapter 把 Go 标准库 log/slog 的日志转交给 zllog。
//
// ============================================================================
// slog 适配器 - 使用 zllog 输出第三方库的日志
// ============================================================================
//
// slog 是 Go 标准库的日志接口。很多第三方库只接受 *slog.Logger，它们不可能依赖 zllog；
// 用本适配器给它们一个“插头是 slog、出口是 zllog”的 logger，第三方库的日志就会和业务日志
// 落到同一个文件、同一套字段，并带 trace_id。
//
// 用法示例：
//
//	import (
//	    "log/slog"
//	    "github.com/zlxdbj/zllog/adapter/slogadapter"
//	)
//
//	logger := slog.New(slogadapter.New("mcp_sdk")) // "mcp_sdk" 即日志里的 module
//	someThirdPartyLib.SetLogger(logger)
//
// 特性：
//   - 级别：slog 的 Debug / Info / Warn / Error 对应 zllog 同名级别；介于两档之间的级别归入较低一档
//   - 字段：属性按原类型输出，slog.Group 展开为 "组名.字段名"，WithAttrs / WithGroup 语义与 slog 一致
//   - 错误：ERROR 级别下键名为 err / error 的属性记到 error 字段；其余错误作为普通字段保留，任何级别都不丢
//   - Enabled 跟随 zllog 的全局日志级别；日志经 zllog 当前生效的 Logger 实现输出（含自定义实现）
//
// 注意：经本适配器转入的日志，caller 字段指向适配器自身（与 gormadapter 相同），没有定位价值，
// 排查时以 module 与 message 为准。
package slogadapter

import (
	"context"
	"log/slog"
	"strings"

	"github.com/rs/zerolog"
	"github.com/zlxdbj/zllog"
)

// ============================================================================
// Handler - slog.Handler 实现
// ============================================================================

// Handler 实现 slog.Handler，把 slog 的记录与字段翻译成 zllog 调用
type Handler struct {
	module string
	emit   emitFunc

	// WithAttrs 累积的字段（已翻译；error 值保留原键名，输出前由 resolveErrors 处理）
	pre []zllog.Field

	// WithGroup 累积的前缀，例如 "request"；为空表示位于根
	group string
}

// New 创建 slog.Handler，日志以 module 记入 zllog
//
// module 通常传第三方库的名字，例如 "mcp_sdk"，便于在日志里区分来源。
//
// 用法示例：
//
//	logger := slog.New(slogadapter.New("mcp_sdk"))
func New(module string) *Handler {
	return &Handler{module: module, emit: emitToZllog}
}

// Enabled 判断该级别是否输出：跟随 zllog 的全局日志级别
func (h *Handler) Enabled(_ context.Context, level slog.Level) bool {
	return zerologLevelOf(level) >= zerolog.GlobalLevel()
}

// Handle 把一条 slog 记录翻译后交给 zllog
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	fields := make([]zllog.Field, 0, len(h.pre)+r.NumAttrs())
	fields = append(fields, h.pre...)

	attrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	fields = translate(h.group, attrs, fields)

	var err error
	fields, err = resolveErrors(r.Level, fields)
	h.emit(ctx, r.Level, h.module, r.Message, err, fields...)
	return nil
}

// WithAttrs 返回附带这些属性的新 Handler（不修改原 Handler，语义与 slog 一致）
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := *h
	next.pre = translate(h.group, attrs, append([]zllog.Field{}, h.pre...))
	return &next
}

// WithGroup 返回带分组前缀的新 Handler（不修改原 Handler，语义与 slog 一致）
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := *h
	next.group = joinKey(h.group, name)
	return &next
}

// ============================================================================
// 内部实现
// ============================================================================

// emitFunc 把一条 slog 记录转交给 zllog；抽成函数变量便于测试替换
type emitFunc func(ctx context.Context, level slog.Level, module, message string, err error, fields ...zllog.Field)

// levelName 把 slog 级别归到 zllog 支持的四档；介于两档之间的级别（如 Info+1）归入较低的一档
func levelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warn"
	default:
		return "error"
	}
}

// zerologLevelOf 返回 slog 级别对应的 zerolog 级别
func zerologLevelOf(level slog.Level) zerolog.Level {
	switch levelName(level) {
	case "debug":
		return zerolog.DebugLevel
	case "info":
		return zerolog.InfoLevel
	case "warn":
		return zerolog.WarnLevel
	default:
		return zerolog.ErrorLevel
	}
}

// emitToZllog 按级别调用 zllog 的公开日志函数（经当前生效的 Logger 实现输出）
func emitToZllog(ctx context.Context, level slog.Level, module, message string, err error, fields ...zllog.Field) {
	switch levelName(level) {
	case "debug":
		zllog.Debug(ctx, module, message, fields...)
	case "info":
		zllog.Info(ctx, module, message, fields...)
	case "warn":
		zllog.Warn(ctx, module, message, fields...)
	default:
		zllog.Error(ctx, module, message, err, fields...)
	}
}

// translate 把 slog 属性列表翻译成 zllog 字段，追加到 out 后返回；组属性展开为 "组名.字段名"
//
// 值为 error 的属性先原样保留（键名 + error 值），输出前再由 resolveErrors 按级别处理
func translate(prefix string, attrs []slog.Attr, out []zllog.Field) []zllog.Field {
	for _, a := range attrs {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			continue // 空属性是 slog 的分隔符
		}
		if a.Value.Kind() == slog.KindGroup {
			out = translate(joinKey(prefix, a.Key), a.Value.Group(), out)
			continue
		}
		key := joinKey(prefix, a.Key)
		if key == "" {
			continue
		}
		if err, ok := a.Value.Any().(error); ok && err != nil {
			out = append(out, zllog.Field{Key: key, Value: err})
			continue
		}
		out = append(out, valueToField(key, a.Value))
	}
	return out
}

// resolveErrors 处理字段里的 error 值：
//   - ERROR 级别下，键名为 err / error（含分组内的 request.err）的第一个错误作为该条日志的主错误返回，
//     并从字段里移除，最终由 zllog.Error 记到 error 字段
//   - 其余情况一律转成字符串字段，保留各自的键名
//
// 不能把 error 直接当普通字段交给 zllog：zllog 对 error 类型的字段固定记到 error 字段（忽略键名），
// 而且只有 Error 级别才有 err 参数，其余级别下错误会丢
func resolveErrors(level slog.Level, fields []zllog.Field) ([]zllog.Field, error) {
	var mainErr error
	for i := 0; i < len(fields); i++ {
		err, ok := fields[i].Value.(error)
		if !ok {
			continue
		}
		if mainErr == nil && isErrorKey(fields[i].Key) && levelName(level) == "error" {
			mainErr = err
			fields = append(fields[:i], fields[i+1:]...)
			i--
			continue
		}
		fields[i] = zllog.String(fields[i].Key, err.Error())
	}
	return fields, mainErr
}

// isErrorKey 按键的末段名判断是否为“主错误”键：err、error，或分组里的 request.err
func isErrorKey(key string) bool {
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		key = key[i+1:]
	}
	return key == "err" || key == "error"
}

// joinKey 拼接分组前缀与键名；任一方为空时直接返回另一方
func joinKey(prefix, key string) string {
	switch {
	case prefix == "":
		return key
	case key == "":
		return prefix
	default:
		return prefix + "." + key
	}
}

// valueToField 把 slog 值转成同类型的 zllog 字段
func valueToField(key string, v slog.Value) zllog.Field {
	switch v.Kind() {
	case slog.KindString:
		return zllog.String(key, v.String())
	case slog.KindInt64:
		return zllog.Int64(key, v.Int64())
	case slog.KindUint64:
		return zllog.Uint64(key, v.Uint64())
	case slog.KindFloat64:
		return zllog.Float64(key, v.Float64())
	case slog.KindBool:
		return zllog.Bool(key, v.Bool())
	case slog.KindDuration:
		return zllog.Dur(key, v.Duration())
	case slog.KindTime:
		return zllog.Time(key, v.Time())
	default:
		switch x := v.Any().(type) {
		case []byte:
			// zllog 会把 []byte 当 RawJSON 原样写入，普通字节数组这样会破坏 JSON，所以转成字符串
			return zllog.String(key, string(x))
		default:
			return zllog.Any(key, x)
		}
	}
}
