package config

import (
	"fmt"
	"os"
	"time"

	"gemrelay/internal/logging"
)

func Logf(format string, args ...interface{}) {
	now := time.Now()
	if Runtime().LogRequests {
		fmt.Fprintf(os.Stderr, "[%s] %s\n", now.Format("15:04:05"), fmt.Sprintf(format, args...))
	}
	logging.Log(now, format, args...)
}
