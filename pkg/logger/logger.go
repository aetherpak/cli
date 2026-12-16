package logger

import (
	"fmt"
	"io"
	"os"
	"sync"

	"charm.land/lipgloss/v2"
	"charm.land/log/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/term"
	"github.com/mattn/go-isatty"
)

// LogLevel defines the severity of a log entry.
type LogLevel string

const (
	LevelDebug LogLevel = "debug"
	LevelInfo  LogLevel = "info"
	LevelWarn  LogLevel = "warn"
	LevelError LogLevel = "error"
)

var (
	isJSON    bool
	isPlain   bool
	appLogger = log.NewWithOptions(os.Stderr, log.Options{
		ReportTimestamp: true,
	})
	logMutex      sync.Mutex
	logFileHandle *os.File
	logFilePath   string
	isTempLogFile bool
)

// TempDir returns the directory path for temporary files.
// It respects XDG_RUNTIME_DIR if set and pointing to an existing directory.
// Otherwise, it falls back to os.TempDir().
func TempDir() string {
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		if fi, err := os.Stat(xdg); err == nil && fi.IsDir() {
			return xdg
		}
	}
	return os.TempDir()
}

// InitFileLogging configures streaming logs to a file.
// If filePath is empty, a temporary log file is created.
func InitFileLogging(filePath string) error {
	logMutex.Lock()
	defer logMutex.Unlock()

	if logFileHandle != nil {
		_ = logFileHandle.Close()
	}

	var f *os.File
	var err error
	var isTemp bool

	if filePath != "" {
		f, err = os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return fmt.Errorf("failed to open log file %q: %w", filePath, err)
		}
		isTemp = false
	} else {
		f, err = os.CreateTemp(TempDir(), "aetherpak-*.log")
		if err != nil {
			return fmt.Errorf("failed to create temporary log file: %w", err)
		}
		filePath = f.Name()
		isTemp = true
	}

	logFileHandle = f
	logFilePath = filePath
	isTempLogFile = isTemp

	plainFile := &colorprofile.Writer{Forward: f, Profile: colorprofile.NoTTY}
	appLogger.SetOutput(io.MultiWriter(os.Stderr, plainFile))
	return nil
}

// CloseLogFile closes the file logging stream and cleans up temp files if successful.
func CloseLogFile(hasError bool) {
	logMutex.Lock()
	if logFileHandle == nil {
		logMutex.Unlock()
		return
	}

	_ = logFileHandle.Close()
	appLogger.SetOutput(os.Stderr)

	path := logFilePath
	isTemp := isTempLogFile

	logFileHandle = nil
	logFilePath = ""
	isTempLogFile = false
	logMutex.Unlock()

	if isTemp {
		if hasError {
			if isPlain {
				fmt.Fprintf(os.Stderr, "\nDetailed logs written to: %s\n", path)
			} else {
				style := lipgloss.NewStyle().Foreground(lipgloss.Color("86")).Bold(true)
				lipgloss.Fprintf(os.Stderr, "\nDetailed logs written to: %s\n", style.Render(path))
			}
		} else {
			_ = os.Remove(path)
		}
	}
}

// Init configures the logger parameters.
func Init(verbose, useJSON, usePlain bool) {
	isJSON = useJSON
	if os.Getenv("CI") != "" {
		usePlain = true
	}
	isPlain = usePlain
	if useJSON {
		appLogger.SetFormatter(log.JSONFormatter)
	} else {
		appLogger.SetFormatter(log.TextFormatter)
	}

	if verbose {
		appLogger.SetLevel(log.DebugLevel)
	} else {
		appLogger.SetLevel(log.InfoLevel)
	}

	if isPlain {
		appLogger.SetColorProfile(colorprofile.NoTTY)
	} else {
		appLogger.SetColorProfile(colorprofile.Detect(os.Stderr, os.Environ()))
	}
}

// IsPlain returns whether the logger is in plain text mode.
func IsPlain() bool {
	return isPlain
}

// SuccessBanner prints a beautiful success completion box to os.Stdout.
func SuccessBanner(title, message string) {
	logMutex.Lock()
	if logFileHandle != nil {
		fmt.Fprintf(logFileHandle, "\n✔  %s\n%s\n\n", title, message)
	}
	logMutex.Unlock()

	if isJSON {
		appLogger.Infof("%s: %s", title, message)
		return
	}
	if isPlain {
		fmt.Fprintf(os.Stdout, "\n✔  %s\n%s\n\n", title, message)
		return
	}

	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("42"))

	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("42")).
		Padding(1, 2).
		Margin(1, 0)

	width := 80
	if isatty.IsTerminal(os.Stdout.Fd()) {
		if w, _, err := term.GetSize(uintptr(os.Stdout.Fd())); err == nil && w > 15 {
			width = w
		}
	}
	if width > 100 {
		width = 100
	}
	boxStyle = boxStyle.Width(width - 8)

	content := fmt.Sprintf("%s\n%s", titleStyle.Render("✔  "+title), message)
	lipgloss.Fprintln(os.Stdout, boxStyle.Render(content))
}

// ErrorBanner prints a beautiful error box to os.Stderr.
func ErrorBanner(title, message string) {
	logMutex.Lock()
	if logFileHandle != nil {
		fmt.Fprintf(logFileHandle, "\n✘  %s\n%s\n\n", title, message)
	}
	logMutex.Unlock()

	if isJSON {
		appLogger.Errorf("%s: %s", title, message)
		return
	}
	if isPlain {
		fmt.Fprintf(os.Stderr, "\n✘  %s\n%s\n\n", title, message)
		return
	}

	titleStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("203"))

	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("203")).
		Padding(1, 2).
		Margin(1, 0)

	width := 80
	if isatty.IsTerminal(os.Stderr.Fd()) {
		if w, _, err := term.GetSize(uintptr(os.Stderr.Fd())); err == nil && w > 15 {
			width = w
		}
	}
	if width > 100 {
		width = 100
	}
	boxStyle = boxStyle.Width(width - 8)

	content := fmt.Sprintf("%s\n%s", titleStyle.Render("✘  "+title), message)
	lipgloss.Fprintln(os.Stderr, boxStyle.Render(content))
}

// Log emits a log line with a specific level and format arguments.
func Log(level LogLevel, format string, v ...interface{}) {
	switch level {
	case LevelDebug:
		appLogger.Debugf(format, v...)
	case LevelWarn:
		appLogger.Warnf(format, v...)
	case LevelError:
		appLogger.Errorf(format, v...)
	default:
		appLogger.Infof(format, v...)
	}
}

// Info logs an informational message.
func Info(format string, v ...interface{}) {
	appLogger.Infof(format, v...)
}

// Warn logs a warning message.
func Warn(format string, v ...interface{}) {
	appLogger.Warnf(format, v...)
}

// Debug logs a debug-level message.
func Debug(format string, v ...interface{}) {
	appLogger.Debugf(format, v...)
}

// Error logs an error message.
func Error(format string, v ...interface{}) {
	appLogger.Errorf(format, v...)
}

// HasLogFile returns true if a log file is currently initialized.
func HasLogFile() bool {
	logMutex.Lock()
	defer logMutex.Unlock()
	return logFileHandle != nil
}

// logFileWriterWrapper implements io.Writer and writes to the global log file handle.
type logFileWriterWrapper struct{}

func (w logFileWriterWrapper) Write(p []byte) (n int, err error) {
	logMutex.Lock()
	defer logMutex.Unlock()
	if logFileHandle == nil {
		return 0, os.ErrClosed
	}
	return logFileHandle.Write(p)
}

// LogFileWriter returns an io.Writer that writes to the current log file.
// If no log file is initialized, it returns a writer that discards all inputs or errors.
func LogFileWriter() io.Writer {
	return logFileWriterWrapper{}
}
