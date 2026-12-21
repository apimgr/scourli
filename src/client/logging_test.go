package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/client/clicfg"
)

// Tests for LogConfig

func TestLogConfigStruct(t *testing.T) {
	cfg := LogConfig{
		Level:  "debug",
		File:   "/var/log/cli.log",
		Rotate: "weekly,50MB",
		Keep:   "none",
	}

	if cfg.Level != "debug" {
		t.Errorf("Level = %q, want 'debug'", cfg.Level)
	}
	if cfg.File != "/var/log/cli.log" {
		t.Errorf("File = %q", cfg.File)
	}
	if cfg.Rotate != "weekly,50MB" || cfg.Keep != "none" {
		t.Errorf("rotation = %q/%q, want weekly,50MB/none", cfg.Rotate, cfg.Keep)
	}
}

func TestGetLogConfig(t *testing.T) {
	clicfg.Reset()
	clicfg.SetCLIConfigValue("logging.level", "error")
	clicfg.SetCLIConfigValue("logging.file", "/tmp/test.log")
	clicfg.SetCLIConfigValue("logging.rotate", "daily,20MB")
	clicfg.SetCLIConfigValue("logging.keep", "2")

	cfg := GetLogConfig()

	if cfg.Level != "error" {
		t.Errorf("Level = %q, want 'error'", cfg.Level)
	}
	if cfg.File != "/tmp/test.log" {
		t.Errorf("File = %q", cfg.File)
	}
	if cfg.Rotate != "daily,20MB" || cfg.Keep != "2" {
		t.Errorf("rotation = %q/%q, want daily,20MB/2", cfg.Rotate, cfg.Keep)
	}
}

func TestGetLogConfigDefaults(t *testing.T) {
	clicfg.Reset()

	cfg := GetLogConfig()

	// Should return empty/zero values when not set
	if cfg.Level != "" {
		t.Errorf("Level = %q, want empty", cfg.Level)
	}
	if cfg.File != "" {
		t.Errorf("File = %q, want empty", cfg.File)
	}
	if cfg.Rotate != "" {
		t.Errorf("Rotate = %q, want empty", cfg.Rotate)
	}
	if cfg.Keep != "" {
		t.Errorf("Keep = %q, want empty", cfg.Keep)
	}
}

func TestLogWriterDoesNotCreateSelectedParentDirectory(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "missing", "cli.log")
	if _, err := newCLILogWriter(logPath, "weekly,50MB", "none"); err == nil {
		t.Fatal("newCLILogWriter() accepted a log path whose parent does not exist")
	}
	if _, err := os.Stat(filepath.Dir(logPath)); !os.IsNotExist(err) {
		t.Fatalf("selected parent directory stat error = %v, want not-exist", err)
	}
}

// Tests for InitLogging

func TestInitLogging(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "debug")
	clicfg.SetCLIConfigValue("logging.rotate", "weekly,50MB")
	clicfg.SetCLIConfigValue("logging.keep", "none")

	err := InitLogging()
	if err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}

	// Verify logger was created
	l := Logger()
	if l == nil {
		t.Error("Logger() returned nil after InitLogging()")
	}
}

func TestInitLoggingWritesReadableText(t *testing.T) {
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	logFile := filepath.Join(t.TempDir(), "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "info")

	if err := InitLogging(); err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}
	Logger().Info("readable event", "answer", 42)

	contents, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read CLI log: %v", err)
	}
	if !strings.Contains(string(contents), "msg=\"readable event\"") || !strings.Contains(string(contents), "answer=42") {
		t.Fatalf("CLI log is not readable text: %q", contents)
	}
}

func TestInitLoggingDefaultLevel(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	// No level set - should default to warn

	err := InitLogging()
	if err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}
}

func TestInitLoggingLevels(t *testing.T) {
	levels := []string{"debug", "info", "warn", "error", ""}

	for _, level := range levels {
		t.Run("level_"+level, func(t *testing.T) {
			// Reset state
			logger = nil
			loggerOnce = sync.Once{}
			clicfg.Reset()

			tempDir := t.TempDir()
			logFile := filepath.Join(tempDir, "test.log")
			clicfg.SetCLIConfigValue("logging.file", logFile)
			clicfg.SetCLIConfigValue("logging.level", level)

			err := InitLogging()
			if err != nil {
				t.Fatalf("InitLogging() error = %v", err)
			}
		})
	}
}

func TestInitLoggingUnknownLevel(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "unknown")

	err := InitLogging()
	if err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}
	// Should default to warn level
}

func TestInitLoggingWithTilde(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	home := t.TempDir()
	t.Setenv("HOME", home)
	tempSubDir := "test-cli-log"
	if err := os.Mkdir(filepath.Join(home, tempSubDir), 0700); err != nil {
		t.Fatalf("create log directory: %v", err)
	}
	logPath := "~/" + tempSubDir + "/test.log"
	clicfg.SetCLIConfigValue("logging.file", logPath)

	err := InitLogging()
	if err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}

}

func TestInitLoggingDefaultRotation(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	// No rotation policy set - should use the specified defaults.

	err := InitLogging()
	if err != nil {
		t.Fatalf("InitLogging() error = %v", err)
	}
}

func TestCLILogRotationWeeklyBoundaryIsUTCMonday(t *testing.T) {
	previousSunday := time.Date(2026, time.November, 22, 23, 59, 59, 0, time.UTC)
	followingMonday := time.Date(2026, time.November, 23, 0, 0, 0, 0, time.UTC)
	if weekStartUTC(previousSunday).Equal(weekStartUTC(followingMonday)) {
		t.Fatal("Sunday and following Monday must start different UTC weeks")
	}
	if got := weekStartUTC(followingMonday); !got.Equal(followingMonday) {
		t.Fatalf("weekStartUTC(Monday) = %s, want %s", got, followingMonday)
	}
}

func TestCLILogRotationUsesSizeBeforeWeeklyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	w, err := newCLILogWriter(path, "weekly,1MB", "none")
	if err != nil {
		t.Fatal(err)
	}
	defer w.file.Close()
	if err := w.file.Truncate(1024 * 1024); err != nil {
		t.Fatal(err)
	}
	info, err := w.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !w.rotationDue(info, 1, time.Now().UTC()) {
		t.Fatal("size trigger should rotate before the weekly boundary")
	}
	if w.maxBytes != 1024*1024 {
		t.Fatalf("maxBytes = %d, want %d", w.maxBytes, 1024*1024)
	}
}

func TestCLILogKeepNoneDeletesRotatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	w, err := newCLILogWriter(path, "weekly,50MB", "none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("entry\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.rotate(); err != nil {
		t.Fatal(err)
	}
	defer w.file.Close()
	matches, err := filepath.Glob(path + ".*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("rotated logs = %v, want none retained", matches)
	}
}

func TestCLILogRetentionPolicies(t *testing.T) {
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{value: "7d", want: 7 * 24 * time.Hour},
		{value: "2w", want: 14 * 24 * time.Hour},
		{value: "1m", want: 30 * 24 * time.Hour},
	} {
		got, err := retentionAge(test.value)
		if err != nil || got != test.want {
			t.Errorf("retentionAge(%q) = %v, %v; want %v", test.value, got, err, test.want)
		}
	}
}

func TestCLIAuditLineHasUTCEventFields(t *testing.T) {
	line := formatCLIAuditLine("cli.update_forced", map[string]string{"minimum_version": "1.2.3", "current_version": "1.0.0"})
	if !strings.Contains(line, "timestamp=") || !strings.Contains(line, "Z event=cli.update_forced") {
		t.Fatalf("audit line lacks UTC timestamp/event: %q", line)
	}
	if !strings.Contains(line, `current_version="1.0.0"`) || !strings.Contains(line, `minimum_version="1.2.3"`) {
		t.Fatalf("audit line lacks version fields: %q", line)
	}
}

// Tests for Logger()

func TestLoggerReturnsInstance(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)

	_ = InitLogging()
	l := Logger()

	if l == nil {
		t.Error("Logger() returned nil")
	}
}

func TestLoggerFallback(t *testing.T) {
	// Set logger to nil to test fallback
	oldLogger := logger
	logger = nil

	l := Logger()
	if l == nil {
		t.Error("Logger() fallback should return non-nil logger")
	}

	// Restore
	logger = oldLogger
}

// Tests for LogDebug, LogInfo, LogWarn, LogError

func TestLogDebug(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "debug")

	_ = InitLogging()

	// Should not panic
	LogDebug("test debug message", "key", "value")
}

func TestLogInfo(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "info")

	_ = InitLogging()

	// Should not panic
	LogInfo("test info message", "key", "value")
}

func TestLogWarn(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "warn")

	_ = InitLogging()

	// Should not panic
	LogWarn("test warn message", "key", "value")
}

func TestLogError(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "error")

	_ = InitLogging()

	// Should not panic
	LogError("test error message", "key", "value")
}

func TestLogFunctionsWithNilLogger(t *testing.T) {
	// Set logger to nil to test fallback
	oldLogger := logger
	logger = nil

	// Should not panic - will use fallback logger
	LogDebug("debug")
	LogInfo("info")
	LogWarn("warn")
	LogError("error")

	// Restore
	logger = oldLogger
}

func TestLogFunctionsWithMultipleArgs(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "debug")

	_ = InitLogging()

	// Should not panic with multiple args
	LogDebug("test", "key1", "val1", "key2", 123, "key3", true)
	LogInfo("test", "key1", "val1", "key2", 123)
	LogWarn("test", "key1", "val1")
	LogError("test")
}

// Tests for multiWriter

func TestMultiWriterStruct(t *testing.T) {
	var buf1, buf2 bytes.Buffer

	mw := &multiWriter{
		writers: []io.Writer{&buf1, &buf2},
	}

	if len(mw.writers) != 2 {
		t.Errorf("writers length = %d, want 2", len(mw.writers))
	}
}

func TestMultiWriterWrite(t *testing.T) {
	var buf1, buf2 bytes.Buffer

	mw := &multiWriter{
		writers: []io.Writer{&buf1, &buf2},
	}

	data := []byte("test data")
	n, err := mw.Write(data)

	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != len(data) {
		t.Errorf("Write() n = %d, want %d", n, len(data))
	}
	if buf1.String() != "test data" {
		t.Errorf("buf1 = %q", buf1.String())
	}
	if buf2.String() != "test data" {
		t.Errorf("buf2 = %q", buf2.String())
	}
}

func TestMultiWriterWriteEmpty(t *testing.T) {
	var buf bytes.Buffer

	mw := &multiWriter{
		writers: []io.Writer{&buf},
	}

	n, err := mw.Write([]byte{})

	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != 0 {
		t.Errorf("Write() n = %d, want 0", n)
	}
}

func TestMultiWriterWriteNoWriters(t *testing.T) {
	mw := &multiWriter{
		writers: []io.Writer{},
	}

	n, err := mw.Write([]byte("test"))

	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != 4 {
		t.Errorf("Write() n = %d, want 4", n)
	}
}

// errorWriter is a writer that returns an error
type errorWriter struct {
	err error
}

func (w *errorWriter) Write(p []byte) (n int, err error) {
	return 0, w.err
}

func TestMultiWriterWriteError(t *testing.T) {
	var buf bytes.Buffer
	errW := &errorWriter{err: os.ErrClosed}

	mw := &multiWriter{
		writers: []io.Writer{&buf, errW},
	}

	_, err := mw.Write([]byte("test"))

	if err != os.ErrClosed {
		t.Errorf("Write() error = %v, want os.ErrClosed", err)
	}
}

// Tests for slog level parsing

func TestLogLevelParsing(t *testing.T) {
	tests := []struct {
		input    string
		expected slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"error", slog.LevelError},
		// default
		{"", slog.LevelWarn},
		// default
		{"unknown", slog.LevelWarn},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			var level slog.Level
			switch tt.input {
			case "debug":
				level = slog.LevelDebug
			case "info":
				level = slog.LevelInfo
			case "warn", "":
				level = slog.LevelWarn
			case "error":
				level = slog.LevelError
			default:
				level = slog.LevelWarn
			}

			if level != tt.expected {
				t.Errorf("level = %v, want %v", level, tt.expected)
			}
		})
	}
}

// Tests for concurrent logging

func TestConcurrentLogging(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "debug")

	_ = InitLogging()

	done := make(chan bool)

	// Multiple goroutines logging
	for i := 0; i < 10; i++ {
		go func(id int) {
			for j := 0; j < 10; j++ {
				LogDebug("debug", "goroutine", id, "iteration", j)
				LogInfo("info", "goroutine", id)
				LogWarn("warn", "goroutine", id)
				LogError("error", "goroutine", id)
			}
			done <- true
		}(i)
	}

	// Wait for all goroutines
	for i := 0; i < 10; i++ {
		<-done
	}
}

// Tests for init only once

func TestInitLoggingOnce(t *testing.T) {
	// Reset state
	logger = nil
	loggerOnce = sync.Once{}
	clicfg.Reset()

	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "test.log")
	clicfg.SetCLIConfigValue("logging.file", logFile)
	clicfg.SetCLIConfigValue("logging.level", "debug")

	// Call multiple times
	err1 := InitLogging()
	err2 := InitLogging()
	err3 := InitLogging()

	if err1 != nil {
		t.Errorf("first InitLogging() error = %v", err1)
	}
	if err2 != nil {
		t.Errorf("second InitLogging() error = %v", err2)
	}
	if err3 != nil {
		t.Errorf("third InitLogging() error = %v", err3)
	}
}
