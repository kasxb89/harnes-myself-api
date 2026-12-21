package logger

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func retainedContent(t *testing.T, writer *rotatingLogFile) string {
	t.Helper()
	var content strings.Builder
	for i := 1; i <= writer.backups; i++ {
		data, err := os.ReadFile(writer.archive(i))
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		assert.LessOrEqual(t, int64(len(data)), writer.limit)
		assert.True(t, utf8.Valid(data))
		content.Write(data)
	}
	data, err := os.ReadFile(writer.path)
	require.NoError(t, err)
	assert.LessOrEqual(t, int64(len(data)), writer.limit)
	assert.True(t, utf8.Valid(data))
	content.Write(data)
	return content.String()
}

func TestLogFileBoundsBytesAndRetainsWholeUTF8Records(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "oneapi-20261201000000.log")
	require.NoError(t, os.WriteFile(legacy, []byte("original diagnostic"), 0600))
	writer, err := newRotatingLogFile(filepath.Join(dir, "oneapi-runtime.log"), 20, 3)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	var expected strings.Builder
	for i := range 12 {
		line := fmt.Sprintf("%02d:你好\n", i)
		n, err := writer.Write([]byte(line))
		require.NoError(t, err)
		require.Equal(t, len(line), n)
		if i >= 4 {
			expected.WriteString(line)
		}
	}
	assert.Equal(t, expected.String(), retainedContent(t, writer))
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, files, 5) // Four managed files plus the untouched historical log.
	old, err := os.ReadFile(legacy)
	require.NoError(t, err)
	assert.Equal(t, "original diagnostic", string(old))
}

func TestLogFileEmptyAndOversizedWritesLeaveExistingRecord(t *testing.T) {
	writer, err := newRotatingLogFile(filepath.Join(t.TempDir(), "oneapi-runtime.log"), 9, 3)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	_, err = writer.Write([]byte("中文\n"))
	require.NoError(t, err)
	n, err := writer.Write(nil)
	require.NoError(t, err)
	assert.Zero(t, n)
	n, err = writer.Write([]byte("0123456789"))
	require.Error(t, err)
	assert.Zero(t, n)
	assert.Equal(t, "中文\n", retainedContent(t, writer))
	var console bytes.Buffer
	_, err = io.MultiWriter(&console, writer).Write([]byte("0123456789"))
	require.Error(t, err)
	assert.Equal(t, "0123456789", console.String())
	_, err = writer.Write([]byte("你好\n"))
	require.NoError(t, err)
	assert.Equal(t, "中文\n你好\n", retainedContent(t, writer))
}

func TestLogFileRotationConflictPreservesActiveAndUnrelatedPaths(t *testing.T) {
	writer, err := newRotatingLogFile(filepath.Join(t.TempDir(), "oneapi-runtime.log"), 8, 3)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	_, err = writer.Write([]byte("original"))
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(writer.archive(1), 0700))
	n, err := writer.Write([]byte("new"))
	require.Error(t, err)
	assert.Zero(t, n)
	data, err := os.ReadFile(writer.path)
	require.NoError(t, err)
	assert.Equal(t, "original", string(data))
	info, err := os.Stat(writer.archive(1))
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	link := filepath.Join(t.TempDir(), "oneapi-runtime.log")
	require.NoError(t, os.Symlink(writer.path, link))
	_, err = newRotatingLogFile(link, 8, 3)
	require.Error(t, err)
}

func preserveGlobalLogger(t *testing.T) {
	t.Helper()
	setupLogLock.Lock()
	common.LogWriterMu.Lock()
	currentLogPathMu.Lock()
	oldPath, oldFile := currentLogPath, currentLogFile
	oldWriter, oldErrorWriter, oldMode := gin.DefaultWriter, gin.DefaultErrorWriter, gin.Mode()
	currentLogPath, currentLogFile = "", nil
	currentLogPathMu.Unlock()
	common.LogWriterMu.Unlock()
	setupLogLock.Unlock()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() {
		setupLogLock.Lock()
		defer setupLogLock.Unlock()
		common.LogWriterMu.Lock()
		defer common.LogWriterMu.Unlock()
		currentLogPathMu.Lock()
		file := currentLogFile
		currentLogPath, currentLogFile = oldPath, oldFile
		currentLogPathMu.Unlock()
		gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter
		gin.SetMode(oldMode)
		if file != nil {
			require.NoError(t, file.Close())
		}
	})
}

func TestSetupLoggerCoversAccessSystemAndLevelWriters(t *testing.T) {
	dir := t.TempDir()
	preserveGlobalLogger(t)
	require.NoError(t, setupLogger(dir, 256))
	first := currentLogFile
	router := gin.New()
	router.Use(gin.LoggerWithWriter(common.LogWriter))
	router.GET("/probe/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for i := range 6 {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/probe/%d", i), nil))
		require.Equal(t, http.StatusNoContent, response.Code)
	}
	common.SysLog("system-writer-marker")
	LogInfo(nil, "level-writer-marker")
	_, err := common.ErrorLogWriter.Write([]byte("error-proxy-marker\n"))
	require.NoError(t, err)
	require.NoError(t, setupLogger(dir, 256))
	assert.Same(t, first, currentLogFile)
	assert.Equal(t, filepath.Join(dir, "oneapi-runtime.log"), GetCurrentLogPath())
	invalidDir := filepath.Join(dir, "missing", "nested")
	require.Error(t, setupLogger(invalidDir, 256))
	assert.Same(t, first, currentLogFile)
	_, err = common.LogWriter.Write([]byte("after-setup-failure\n"))
	require.NoError(t, err)
	content := retainedContent(t, first)
	for _, marker := range []string{"/probe/5", "system-writer-marker", "level-writer-marker", "error-proxy-marker", "after-setup-failure"} {
		assert.Contains(t, content, marker)
	}
}

func TestSetupLoggerCanSwitchFilesWhileProxiesWrite(t *testing.T) {
	one, two := t.TempDir(), t.TempDir()
	preserveGlobalLogger(t)
	require.NoError(t, setupLogger(one, 256))
	start := make(chan struct{})
	errors := make(chan error, 24)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			for j := range 8 {
				_, err := common.LogWriter.Write(fmt.Appendf(nil, "writer-%d-%d\n", i, j))
				errors <- err
			}
		})
	}
	wg.Go(func() {
		<-start
		for _, dir := range []string{one, two, two, one} {
			errors <- setupLogger(dir, 256)
		}
	})
	close(start)
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	var content bytes.Buffer
	for _, dir := range []string{one, two} {
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			require.NoError(t, err)
			content.Write(data)
		}
	}
	for i := range 2 {
		for j := range 8 {
			assert.Contains(t, content.String(), fmt.Sprintf("writer-%d-%d\n", i, j))
		}
	}
}
