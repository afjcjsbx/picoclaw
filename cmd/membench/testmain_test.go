package main

import (
	"os"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

func TestMain(m *testing.M) {
	logger.SetLevel(logger.WARN)
	os.Exit(m.Run())
}
