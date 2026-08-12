package logger

import (
	"fmt"
	"strings"
	"time"

	env "gitlab.com/avarf/getenvs"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var Logger = LogInit()

func GetLoggerLevel(level string) zapcore.Level {
	switch strings.ToLower(level) {
	case "debug":
		return zapcore.DebugLevel
	case "error":
		return zapcore.ErrorLevel
	case "warn", "warning":
		return zapcore.WarnLevel
	default:
		return zapcore.InfoLevel
	}
}

func Info(args ...any) {
	if len(args) == 0 {
		return
	}

	// Если только один аргумент или первый не строка - просто логируем
	if len(args) == 1 {
		Logger.Info(args[0])
		return
	}

	// Если первый аргумент - строка, используем как формат
	if format, ok := args[0].(string); ok {
		Logger.Infof(format, args[1:]...)
	} else {
		// Иначе склеиваем все аргументы
		Logger.Info(fmt.Sprint(args...))
	}
}

func Debug(args ...any) {
	if len(args) == 0 {
		return
	}

	if len(args) == 1 {
		Logger.Debug(args[0])
		return
	}

	if format, ok := args[0].(string); ok {
		Logger.Debugf(format, args[1:]...)
	} else {
		Logger.Debug(fmt.Sprint(args...))
	}
}

func Warn(args ...any) {
	if len(args) == 0 {
		return
	}

	if len(args) == 1 {
		Logger.Warn(args[0])
		return
	}

	if format, ok := args[0].(string); ok {
		Logger.Warnf(format, args[1:]...)
	} else {
		Logger.Warn(fmt.Sprint(args...))
	}
}

func Error(args ...any) {
	if len(args) == 0 {
		return
	}

	if len(args) == 1 {
		Logger.Error(args[0])
		return
	}

	if format, ok := args[0].(string); ok {
		Logger.Errorf(format, args[1:]...)
	} else {
		Logger.Error(fmt.Sprint(args...))
	}
}

func Fatal(args ...any) {
	if len(args) == 0 {
		return
	}

	if len(args) == 1 {
		Logger.Fatal(args[0])
		return
	}

	if format, ok := args[0].(string); ok {
		Logger.Fatalf(format, args[1:]...)
	} else {
		Logger.Fatal(fmt.Sprint(args...))
	}
}

func Fatalf(message string, err error) {
	Logger.Fatalf("%s: %v", message, err)
}

func Infow(msg string, keysAndValues ...any) {
	Logger.Infow(msg, keysAndValues...)
}

func Debugw(msg string, keysAndValues ...any) {
	Logger.Debugw(msg, keysAndValues...)
}

func Warnw(msg string, keysAndValues ...any) {
	Logger.Warnw(msg, keysAndValues...)
}

func Errorw(msg string, keysAndValues ...any) {
	Logger.Errorw(msg, keysAndValues...)
}

func LogInit() *zap.SugaredLogger {
	config := zap.NewProductionConfig()
	config.Level = zap.NewAtomicLevelAt(GetLoggerLevel(env.GetEnvString("LOG_LEVEL", "info")))
	config.EncoderConfig.EncodeTime = zapcore.TimeEncoderOfLayout(time.RFC3339)
	config.EncoderConfig.TimeKey = "timestamp"
	config.EncoderConfig.CallerKey = ""

	logger, err := config.Build()
	if err != nil {
		panic(fmt.Sprintf("failed to init logger: %v", err))
	}

	return logger.Sugar()
}
