package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/mediaprobe"
	"github.com/QuantumNous/new-api/pluginkit"
	"github.com/gin-gonic/gin"
)

// H3MaterialValidationError names the original content position, never its
// private URL, inline bytes or multipart filename.
type H3MaterialValidationError struct {
	Code                                  string
	Kind                                  string
	ContentIndex                          int
	KindIndex                             int
	Width, Height                         int
	DurationSeconds, TotalDurationSeconds float64
}

func (e *H3MaterialValidationError) Error() string {
	if e.Code == "h3_material_aspect_ratio_invalid" {
		return fmt.Sprintf("MiniMax-H3 input %s at content position %d must have an aspect ratio between 0.4 and 2.5; received %dx%d", e.Kind, e.ContentIndex, e.Width, e.Height)
	}
	if e.Code == "h3_material_duration_invalid" {
		return "Reference media duration must be between 2 and 15 seconds"
	}
	if e.Code == "h3_material_total_duration_invalid" {
		return "Reference media total duration must not exceed 15 seconds"
	}
	return fmt.Sprintf("MiniMax-H3 input %s at content position %d could not be validated", e.Kind, e.ContentIndex)
}

// ValidateH3MaterialAspectRatios measures dimensions and timed-reference limits
// in the final H3 submit descriptor before funding. It does not change the
// client body, descriptor, roles, order or any reference. A mutable external URL may change after this
// read; its later supplier rejection must still be settled from exact evidence.
func ValidateH3MaterialAspectRatios(c *gin.Context, body any) error {
	var object map[string]any
	if supplied, ok := body.(map[string]any); ok {
		object = supplied
	} else {
		var raw []byte
		switch supplied := body.(type) {
		case json.RawMessage:
			raw = supplied
		case []byte:
			raw = supplied
		case string:
			raw = []byte(supplied)
		default:
			var err error
			raw, err = common.Marshal(body)
			if err != nil {
				return &H3MaterialValidationError{Code: "h3_material_invalid", Kind: "media"}
			}
		}
		if common.Unmarshal(raw, &object) != nil || object == nil {
			return &H3MaterialValidationError{Code: "h3_material_invalid", Kind: "media"}
		}
	}
	items, ok := object["content"].([]any)
	if !ok {
		return &H3MaterialValidationError{Code: "h3_material_invalid", Kind: "media"}
	}
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// ParseMultipartFormReusable owns a newly parsed form on every call.
	// Keep one form for this validation only and remove its temporary spill;
	// the original BodyStorage remains available to the later submit encoder.
	var form *multipart.Form
	defer func() {
		if form != nil {
			_ = form.RemoveAll()
		}
	}()
	counts := make(map[string]int, 3)
	durations := make(map[string]float64, 2)
	for index, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			return &H3MaterialValidationError{Code: "h3_material_invalid", Kind: "media", ContentIndex: index + 1}
		}
		kind, _ := item["type"].(string)
		if kind != "image_url" && kind != "video_url" && kind != "audio_url" {
			continue
		}
		kind = strings.TrimSuffix(kind, "_url")
		counts[kind]++
		failure := &H3MaterialValidationError{Code: "h3_material_unavailable", Kind: kind, ContentIndex: index + 1, KindIndex: counts[kind]}
		limit := int64(50 << 20)
		if kind == "image" {
			limit = 20 << 20
			if item["role"] == "reference_image" {
				limit = 30 << 20
			}
		} else if kind == "audio" {
			limit = 15 << 20
		}
		if constant.MaxFileDownloadMB > 0 && constant.MaxFileDownloadMB < 50 {
			limit = min(limit, int64(constant.MaxFileDownloadMB)<<20)
		}
		payload, ok := item[kind+"_url"].(map[string]any)
		if !ok {
			failure.Code = "h3_material_invalid"
			return failure
		}
		if _, uploaded := payload["url"].(map[string]any); uploaded && form == nil {
			if c == nil || c.Request == nil {
				return failure
			}
			var err error
			form, err = common.ParseMultipartFormReusable(c)
			if err != nil {
				return failure
			}
		}
		content, err := h3MaterialBytes(ctx, payload["url"], limit, form, kind == "image")
		if err != nil {
			return failure
		}
		width, height := 0, 0
		if kind == "image" {
			config, _, err := decodeImageConfig(content)
			if err != nil {
				failure.Code = "h3_material_invalid"
				return failure
			}
			width, height = config.Width, config.Height
		} else {
			metadata, err := mediaprobe.InspectComplete(ctx, content)
			if err != nil || metadata.Kind != kind {
				return failure
			}
			seconds := metadata.DurationSeconds
			if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
				return failure
			}
			failure.DurationSeconds = seconds
			// This is the source-media limit, independent of requested output.
			// Keep the published nominal 15s cap: no invented container-tail
			// tolerance and no implicit trimming or replacement of the reference.
			if seconds < 2 || seconds > 15 {
				failure.Code = "h3_material_duration_invalid"
				return failure
			}
			durations[kind] += seconds
			if durations[kind] > 15 {
				failure.Code = "h3_material_total_duration_invalid"
				failure.TotalDurationSeconds = durations[kind]
				return failure
			}
			if kind == "audio" {
				continue
			}
			width, height = metadata.Width, metadata.Height
		}
		if width <= 0 || height <= 0 {
			failure.Code = "h3_material_invalid"
			return failure
		}
		// Both boundary ratios are inclusive; division avoids overflowing an
		// integer cross-product while comparing decoder-measured dimensions.
		ratio := float64(width) / float64(height)
		if ratio < 0.4 || ratio > 2.5 {
			failure.Code = "h3_material_aspect_ratio_invalid"
			failure.Width, failure.Height = width, height
			return failure
		}
	}
	return nil
}

func h3MaterialBytes(ctx context.Context, source any, limit int64, form *multipart.Form, imageHeader bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var reader io.Reader
	var closeReader io.Closer
	sizeBoundKnown := false
	switch value := source.(type) {
	case string:
		if strings.HasPrefix(value, "data:") {
			header, encoded, found := strings.Cut(value, ",")
			if !found || !strings.HasSuffix(header, ";base64") || int64(base64.StdEncoding.DecodedLen(len(encoded))) > limit+2 {
				return nil, errors.New("invalid material data URL")
			}
			reader = base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded))
			sizeBoundKnown = int64(base64.StdEncoding.DecodedLen(len(encoded))) <= limit
		} else {
			if !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "http://") {
				return nil, errors.New("invalid material URL")
			}
			response, err := DoDownloadRequestWithContext(ctx, value, "h3_material_preflight")
			if err != nil {
				return nil, err
			}
			if response.StatusCode != http.StatusOK || response.ContentLength > limit {
				response.Body.Close()
				return nil, errors.New("material download unavailable")
			}
			reader, closeReader = response.Body, response.Body
			sizeBoundKnown = response.ContentLength >= 0
		}
	case map[string]any:
		ref, _ := value["__fileRef"].(string)
		field, index, valid := pluginkit.ParseFileReference(ref)
		if !valid || form == nil {
			return nil, errors.New("invalid material upload reference")
		}
		files := form.File[field]
		if index >= len(files) || files[index].Size > limit {
			return nil, errors.New("invalid material upload reference")
		}
		var file multipart.File
		file, err := files[index].Open()
		if err != nil {
			return nil, err
		}
		reader, closeReader = file, file
		sizeBoundKnown = true
	default:
		return nil, errors.New("invalid material source")
	}
	if closeReader != nil {
		defer closeReader.Close()
	}
	bounded := io.LimitReader(mediaAssetContextReader{ctx: ctx, source: reader}, limit+1)
	// Most images expose dimensions in their first few KiB. Use this same
	// stream throughout: no Range request or second download. Unknown-length
	// URLs still read to EOF so a short header cannot bypass the size limit.
	var prefix bytes.Buffer
	if imageHeader && sizeBoundKnown {
		for _, target := range []int64{8 << 10, 64 << 10, 256 << 10, 1 << 20} {
			remaining := min(target, limit+1) - int64(prefix.Len())
			if remaining <= 0 {
				break
			}
			_, err := io.CopyN(&prefix, bounded, remaining)
			if int64(prefix.Len()) > limit {
				return nil, errors.New("material bytes unavailable")
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, errors.New("material bytes unavailable")
			}
			if _, _, configErr := decodeImageConfig(prefix.Bytes()); configErr == nil {
				return prefix.Bytes(), nil
			}
			if err != nil {
				return prefix.Bytes(), nil
			}
		}
	}
	// A JPEG may have large APP/ICC segments before its dimensions, and HEIF
	// metadata may be at the end. Fall back within the original file limit
	// rather than treating the fast-path prefix budget as a format limit.
	_, err := prefix.ReadFrom(bounded)
	content := prefix.Bytes()
	if err != nil || int64(len(content)) > limit || len(content) == 0 {
		return nil, errors.New("material bytes unavailable")
	}
	return content, nil
}
