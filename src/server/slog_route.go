package server

import (
	"context"
	"log/slog"

	"github.com/apimgr/scourli/src/logging"
)

type serverSlogHandler struct {
	logger *logging.ServerLogger
	attrs  []slog.Attr
	groups []string
}

func installServerSlogRoute(manager *logging.Manager) func() {
	previous := slog.Default()
	if manager == nil || manager.Server() == nil {
		return func() {}
	}
	slog.SetDefault(slog.New(serverSlogHandler{logger: manager.Server()}))
	return func() { slog.SetDefault(previous) }
}

// LogStartupConsoleInfo records startup completion lines in the server log and
// on the console after the banner has been written.
func (s *Server) LogStartupConsoleInfo(message string) {
	if s == nil || s.logManager == nil || s.logManager.Server() == nil {
		return
	}
	s.logManager.Server().Info(message)
}

func (h serverSlogHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h serverSlogHandler) Handle(_ context.Context, record slog.Record) error {
	fields := make(map[string]interface{}, len(h.attrs)+record.NumAttrs())
	for _, attr := range h.attrs {
		addSlogAttr(fields, h.groups, attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		addSlogAttr(fields, h.groups, attr)
		return true
	})
	h.logger.LogRecord(serverSlogLevel(record.Level), record.Message, fields, false)
	return nil
}

func (h serverSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cloned := h.clone()
	cloned.attrs = append(cloned.attrs, attrs...)
	return cloned
}

func (h serverSlogHandler) WithGroup(name string) slog.Handler {
	cloned := h.clone()
	if name != "" {
		cloned.groups = append(cloned.groups, name)
	}
	return cloned
}

func (h serverSlogHandler) clone() serverSlogHandler {
	return serverSlogHandler{
		logger: h.logger,
		attrs:  append([]slog.Attr(nil), h.attrs...),
		groups: append([]string(nil), h.groups...),
	}
}

func addSlogAttr(fields map[string]interface{}, groups []string, attr slog.Attr) {
	attr.Value = attr.Value.Resolve()
	if attr.Value.Kind() == slog.KindGroup {
		nestedGroups := append(append([]string(nil), groups...), attr.Key)
		for _, child := range attr.Value.Group() {
			addSlogAttr(fields, nestedGroups, child)
		}
		return
	}
	if attr.Key == "" {
		return
	}
	key := attr.Key
	if len(groups) > 0 {
		key = groups[len(groups)-1] + "." + key
		for i := len(groups) - 2; i >= 0; i-- {
			key = groups[i] + "." + key
		}
	}
	fields[key] = attr.Value.Any()
}

func serverSlogLevel(level slog.Level) logging.LogLevel {
	switch {
	case level >= slog.LevelError:
		return logging.LevelError
	case level >= slog.LevelWarn:
		return logging.LevelWarn
	case level >= slog.LevelInfo:
		return logging.LevelInfo
	default:
		return logging.LevelDebug
	}
}
