package utils

import (
	"bytes"
	"errors"
	"testing"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

func TestRecoverAndLogPanics(t *testing.T) {
	ConfigureLogging()

	logHook := NewTestLogHook()
	log.AddHook(logHook)

	func() {
		defer LogPanics(false)
		panic("We crashed")
	}()

	assert.Equal(t, 1, len(logHook.LogEntries))
}

func TestLogPanicsFormatsLogrusEntryAsJSON(t *testing.T) {
	logger := log.StandardLogger()
	output, formatter, reportCaller := logger.Out, logger.Formatter, logger.ReportCaller
	t.Cleanup(func() {
		logger.SetOutput(output)
		logger.SetFormatter(formatter)
		logger.SetReportCaller(reportCaller)
	})
	var logs bytes.Buffer
	logger.SetOutput(&logs)
	logger.SetFormatter(&log.JSONFormatter{})
	logger.SetReportCaller(true)

	func() {
		defer LogPanics(false)
		LogPanic("err", errors.New("broker unavailable"), "Handler failed")
	}()

	assert.Contains(t, logs.String(), `"msg":"Panicked"`)
	assert.Equal(t, 2, bytes.Count(logs.Bytes(), []byte(`"err":"broker unavailable"`)))
}
