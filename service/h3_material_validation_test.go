package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestH3MaterialAspectRatioUsesOriginalBytes(t *testing.T) {
	for _, test := range []struct {
		name          string
		width, height int
		wantError     bool
	}{
		{"wide-boundary", 250, 100, false},
		{"tall-boundary", 40, 100, false},
		{"too-wide", 251, 100, true},
		{"too-tall", 39, 100, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var encoded bytes.Buffer
			require.NoError(t, png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, test.width, test.height))))
			body := map[string]any{"duration": 30, "resolution": "768P", "ratio": "16:9", "content": []any{
				map[string]any{"type": "text", "text": "Keep this original plan"},
				map[string]any{"type": "image_url", "role": "reference_image", "width": 100, "height": 100,
					"image_url": map[string]any{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())}},
			}}
			before, err := common.Marshal(body)
			require.NoError(t, err)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/video/generations", nil)
			err = ValidateH3MaterialAspectRatios(c, body)
			if test.wantError {
				var rejected *H3MaterialValidationError
				require.ErrorAs(t, err, &rejected)
				assert.Equal(t, "h3_material_aspect_ratio_invalid", rejected.Code)
				assert.Equal(t, 2, rejected.ContentIndex)
				assert.Equal(t, test.width, rejected.Width)
				assert.Equal(t, test.height, rejected.Height)
			} else {
				require.NoError(t, err)
			}
			after, marshalErr := common.Marshal(body)
			require.NoError(t, marshalErr)
			assert.Equal(t, before, after, "duration, role, order and original reference must remain unchanged")
		})
	}
	textOnly := `{"duration":30,"content":[{"type":"text","text":"Original text only"}]}`
	require.NoError(t, ValidateH3MaterialAspectRatios(nil, textOnly))
}

func TestH3MaterialMultipartPrecheckKeepsOriginalUploadReadable(t *testing.T) {
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, image.NewNRGBA(image.Rect(0, 0, 300, 100))))
	var request bytes.Buffer
	writer := multipart.NewWriter(&request)
	part, err := writer.CreateFormFile("reference_image", "original.png")
	require.NoError(t, err)
	_, err = part.Write(pngBytes.Bytes())
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/video/generations", &request)
	c.Request.Header.Set("Content-Type", writer.FormDataContentType())
	body := map[string]any{"content": []any{map[string]any{"type": "image_url", "role": "reference_image", "image_url": map[string]any{
		"url": map[string]any{"__fileRef": "request_file:reference_image", "encoding": "dataUrl", "mimeType": "image/png", "maxBytes": 30 << 20},
	}}}}
	var rejected *H3MaterialValidationError
	require.ErrorAs(t, ValidateH3MaterialAspectRatios(c, body), &rejected)
	assert.Equal(t, "h3_material_aspect_ratio_invalid", rejected.Code)
	form, err := common.ParseMultipartFormReusable(c)
	require.NoError(t, err)
	defer form.RemoveAll()
	file, err := form.File["reference_image"][0].Open()
	require.NoError(t, err)
	defer file.Close()
	var copied bytes.Buffer
	_, err = copied.ReadFrom(file)
	require.NoError(t, err)
	assert.Equal(t, pngBytes.Bytes(), copied.Bytes(), "precheck must not consume or delete the later provider upload")
}

func TestH3MaterialURLPrecheckUsesBoundedProtectedDownload(t *testing.T) {
	fetch := system_setting.GetFetchSetting()
	originalFetch := *fetch
	originalClient, originalProtected := httpClient, ssrfProtectedHTTPClient
	originalWorker := system_setting.WorkerUrl
	t.Cleanup(func() {
		*fetch = originalFetch
		httpClient, ssrfProtectedHTTPClient = originalClient, originalProtected
		system_setting.WorkerUrl = originalWorker
	})
	system_setting.WorkerUrl = ""
	fetch.EnableSSRFProtection = true
	fetch.AllowPrivateIp = true
	fetch.DomainFilterMode, fetch.IpFilterMode = false, false
	fetch.DomainList, fetch.IpList = nil, nil
	fetch.ApplyIPFilterForDomain = true
	var requests atomic.Int32
	var imageBytes bytes.Buffer
	require.NoError(t, png.Encode(&imageBytes, image.NewNRGBA(image.Rect(0, 0, 300, 100))))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(imageBytes.Bytes())
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)
	fetch.AllowedPorts = []string{parsed.Port()}
	InitHttpClient()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/video/generations", nil)
	body := map[string]any{"content": []any{map[string]any{"type": "image_url", "role": "first_frame", "image_url": map[string]any{"url": server.URL + "/private-original?token=preserved"}}}}
	before, err := common.Marshal(body)
	require.NoError(t, err)
	var rejected *H3MaterialValidationError
	require.ErrorAs(t, ValidateH3MaterialAspectRatios(c, body), &rejected)
	assert.Equal(t, "h3_material_aspect_ratio_invalid", rejected.Code)
	assert.EqualValues(t, 1, requests.Load())
	assert.NotContains(t, rejected.Error(), "token=")
	after, err := common.Marshal(body)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	fetch.AllowPrivateIp = false
	require.ErrorAs(t, ValidateH3MaterialAspectRatios(c, body), &rejected)
	assert.Equal(t, "h3_material_unavailable", rejected.Code)
	assert.EqualValues(t, 1, requests.Load(), "blocked private URLs must not be downloaded")

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	c.Request = c.Request.WithContext(cancelled)
	require.ErrorAs(t, ValidateH3MaterialAspectRatios(c, body), &rejected)
	assert.Equal(t, "h3_material_unavailable", rejected.Code)
	assert.EqualValues(t, 1, requests.Load())
}

func TestH3MaterialDownloadContextKeepsWorkerTransport(t *testing.T) {
	fetch := system_setting.GetFetchSetting()
	originalFetch := *fetch
	originalClient, originalProtected := httpClient, ssrfProtectedHTTPClient
	originalWorker, originalKey := system_setting.WorkerUrl, system_setting.WorkerValidKey
	originalAllowHTTP := system_setting.WorkerAllowHttpImageRequestEnabled
	t.Cleanup(func() {
		*fetch = originalFetch
		httpClient, ssrfProtectedHTTPClient = originalClient, originalProtected
		system_setting.WorkerUrl, system_setting.WorkerValidKey = originalWorker, originalKey
		system_setting.WorkerAllowHttpImageRequestEnabled = originalAllowHTTP
	})
	fetch.EnableSSRFProtection, fetch.AllowPrivateIp = true, true
	fetch.DomainFilterMode, fetch.IpFilterMode = false, false
	fetch.DomainList, fetch.IpList = nil, nil
	fetch.ApplyIPFilterForDomain = true
	var hits atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var request WorkerRequest
		assert.NoError(t, common.DecodeJson(r.Body, &request))
		assert.Equal(t, "fixture-only-worker-key", request.Key)
		assert.Equal(t, "http://127.0.0.1/original-material", request.URL)
		_, _ = w.Write([]byte("original-worker-material"))
	}))
	defer worker.Close()
	parsed, err := url.Parse(worker.URL)
	require.NoError(t, err)
	fetch.AllowedPorts = []string{"80", parsed.Port()}
	system_setting.WorkerUrl, system_setting.WorkerValidKey = worker.URL, "fixture-only-worker-key"
	system_setting.WorkerAllowHttpImageRequestEnabled = true
	InitHttpClient()
	for _, legacy := range []bool{false, true} {
		var response *http.Response
		if legacy {
			response, err = DoDownloadRequest("http://127.0.0.1/original-material")
		} else {
			response, err = DoDownloadRequestWithContext(t.Context(), "http://127.0.0.1/original-material")
		}
		require.NoError(t, err)
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		require.NoError(t, readErr)
		assert.Equal(t, "original-worker-material", string(body))
	}
	assert.EqualValues(t, 2, hits.Load())
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = DoDownloadRequestWithContext(cancelled, "http://127.0.0.1/original-material")
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled))
	assert.EqualValues(t, 2, hits.Load(), "cancelled validation must not issue a Worker POST")
}

func TestH3MaterialInvalidSourceDoesNotExposePrivateData(t *testing.T) {
	for _, source := range []any{
		"data:image/png;base64,not-valid-secret-payload",
		"file:///private/customer.png",
		map[string]any{"__fileRef": "request_file:unowned", "encoding": "dataUrl"},
	} {
		body := map[string]any{"content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": source}}}}
		err := ValidateH3MaterialAspectRatios(nil, body)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
		assert.NotContains(t, err.Error(), "/private")
	}
	_, err := h3MaterialBytes(t.Context(), "data:image/png;base64,"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 8)), 4, nil, false)
	require.Error(t, err)
}

func TestH3MaterialVideoUsesExistingByteOnlyProbe(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable for the local synthetic video fixture")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	for _, test := range []struct {
		name, size string
		wantError  bool
	}{{"valid", "48x32", false}, {"too-wide", "120x32", true}} {
		t.Run(test.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s="+test.size+":r=24:d=0.2", "-c:v", "mpeg4", "-movflags", "frag_keyframe+empty_moov", "-f", "mp4", "pipe:1")
			data, err := cmd.Output()
			require.NoError(t, err)
			body := map[string]any{"content": []any{map[string]any{"type": "video_url", "role": "reference_video", "video_url": map[string]any{"url": "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(data)}}}}
			err = ValidateH3MaterialAspectRatios(nil, body)
			if test.wantError {
				var rejected *H3MaterialValidationError
				require.ErrorAs(t, err, &rejected)
				assert.Equal(t, "h3_material_aspect_ratio_invalid", rejected.Code)
			} else {
				require.NoError(t, err)
			}
		})
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := h3MaterialBytes(cancelled, "https://example.test/material", 50<<20, nil, false)
	assert.True(t, errors.Is(err, context.Canceled))
	assert.NotContains(t, strings.ToLower(err.Error()), "example.test")
}

type h3MaterialHeaderReader struct {
	reader *bytes.Reader
	read   int
	closed bool
}

func (r *h3MaterialHeaderReader) Read(destination []byte) (int, error) {
	n, err := r.reader.Read(destination)
	r.read += n
	return n, err
}

func (r *h3MaterialHeaderReader) Close() error {
	r.closed = true
	return nil
}

type h3MaterialHeaderTransport struct {
	body  *h3MaterialHeaderReader
	calls int
}

func (r *h3MaterialHeaderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/png"}},
		ContentLength: r.body.reader.Size(), Body: r.body, Request: request}, nil
}

func TestH3MaterialImageHeaderStopsOneDownloadEarly(t *testing.T) {
	fetch := system_setting.GetFetchSetting()
	originalFetch := *fetch
	originalClient, originalProtected := httpClient, ssrfProtectedHTTPClient
	originalWorker := system_setting.WorkerUrl
	t.Cleanup(func() {
		*fetch = originalFetch
		httpClient, ssrfProtectedHTTPClient = originalClient, originalProtected
		system_setting.WorkerUrl = originalWorker
	})
	fetch.EnableSSRFProtection, fetch.AllowPrivateIp = true, true
	fetch.DomainFilterMode, fetch.IpFilterMode = false, false
	fetch.DomainList, fetch.IpList = nil, nil
	fetch.AllowedPorts = []string{"443"}
	system_setting.WorkerUrl = ""
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, image.NewNRGBA(image.Rect(0, 0, 160, 100))))
	// Trailing supplied bytes keep the request large while the original PNG
	// header alone already provides its real dimensions.
	material := append(pngBytes.Bytes(), make([]byte, 2<<20)...)
	reader := &h3MaterialHeaderReader{reader: bytes.NewReader(material)}
	transport := &h3MaterialHeaderTransport{body: reader}
	httpClient = &http.Client{Transport: transport}
	ssrfProtectedHTTPClient = httpClient
	originalURL := "https://127.0.0.1/source/original.png?signature=private-fixture"
	payload := map[string]any{"url": originalURL}
	body := map[string]any{"content": []any{map[string]any{"type": "image_url", "image_url": payload}}}
	require.NoError(t, ValidateH3MaterialAspectRatios(nil, body))
	assert.Equal(t, 1, transport.calls, "the fast path must not start a second GET or Range request")
	assert.LessOrEqual(t, reader.read, 8<<10)
	assert.True(t, reader.closed)
	assert.Equal(t, originalURL, payload["url"])
}

func TestH3MaterialLargeJPEGMetadataKeepsOriginalFallback(t *testing.T) {
	var encoded bytes.Buffer
	require.NoError(t, jpeg.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 160, 100)), nil))
	jpegBytes := encoded.Bytes()
	material := append([]byte{}, jpegBytes[:2]...)
	// Twenty valid APP2 segments put the SOF dimensions beyond the fast-path
	// prefix. This remains a valid JPEG accepted by the existing decoder.
	segment := append([]byte{0xff, 0xe2, 0xff, 0xff}, make([]byte, 65533)...)
	for range 20 {
		material = append(material, segment...)
	}
	material = append(material, jpegBytes[2:]...)
	require.Greater(t, len(material), 1<<20)
	_, _, err := decodeImageConfig(material[:1<<20])
	require.Error(t, err, "this fixture must require the existing full-limit fallback")
	original := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(material)
	payload := map[string]any{"url": original}
	body := map[string]any{"duration": 30, "content": []any{map[string]any{"type": "image_url", "role": "reference_image", "image_url": payload}}}
	require.NoError(t, ValidateH3MaterialAspectRatios(nil, body))
	assert.Equal(t, original, payload["url"])
	assert.Equal(t, 30, body["duration"])
}
