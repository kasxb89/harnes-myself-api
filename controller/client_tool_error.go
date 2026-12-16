package controller

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func ReportClientToolError(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	mediaType, parameters, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" || len(c.Request.Header.Values("Content-Type")) != 1 ||
		(len(c.Request.Header.Values("Content-Encoding")) > 0 && (len(c.Request.Header.Values("Content-Encoding")) != 1 || c.GetHeader("Content-Encoding") != "identity")) ||
		(len(parameters) > 0 && (len(parameters) != 1 || !strings.EqualFold(parameters["charset"], "utf-8"))) {
		common.ApiErrorStatus(c, http.StatusUnsupportedMediaType, common.NewMessage("Invalid parameters"))
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, model.MaxClientToolErrorBodyBytes))
	if err != nil {
		status := http.StatusBadRequest
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			status = http.StatusRequestEntityTooLarge
		}
		common.ApiErrorStatus(c, status, common.NewMessage("Invalid parameters"))
		return
	}
	input, err := model.ParseClientToolError(data)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	entry, err := model.RecordClientToolError(c.GetInt("id"), input)
	if err != nil {
		status, message := http.StatusInternalServerError, "Failed to save"
		if errors.Is(err, model.ErrInvalidClientToolError) {
			status, message = http.StatusBadRequest, "Invalid parameters"
		}
		common.ApiErrorStatus(c, status, common.NewMessage(message))
		return
	}
	common.ApiSuccess(c, gin.H{"received_at": entry.ReceivedAt, "source": "client"})
}

func ListClientToolErrors(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	filter := model.ClientToolErrorFilter{}
	page, size := 1, 20
	for key, values := range query {
		if len(values) != 1 || values[0] == "" {
			err = model.ErrInvalidClientToolError
			break
		}
		value := values[0]
		switch key {
		case "p":
			page, err = strconv.Atoi(value)
		case "page_size":
			size, err = strconv.Atoi(value)
		case "start_timestamp":
			filter.Start, err = strconv.ParseInt(value, 10, 64)
			if filter.Start <= 0 {
				err = model.ErrInvalidClientToolError
			}
		case "end_timestamp":
			filter.End, err = strconv.ParseInt(value, 10, 64)
			if filter.End <= 0 {
				err = model.ErrInvalidClientToolError
			}
		case "username":
			filter.Username = value
			if len(value) > 64 || !utf8.ValidString(value) || strings.TrimSpace(value) != value || strings.ContainsFunc(value, unicode.IsControl) {
				err = model.ErrInvalidClientToolError
			}
		case "model":
			filter.Model = value
			if len(value) > 255 || !utf8.ValidString(value) || strings.TrimSpace(value) != value || strings.ContainsFunc(value, unicode.IsControl) {
				err = model.ErrInvalidClientToolError
			}
		case "code":
			filter.Code = value
			if !model.ValidClientToolErrorCode(value) {
				err = model.ErrInvalidClientToolError
			}
		case "stage":
			filter.Stage = value
			if !model.ValidClientToolErrorStage(value) {
				err = model.ErrInvalidClientToolError
			}
		default:
			err = model.ErrInvalidClientToolError
		}
		if err != nil {
			break
		}
	}
	now := common.GetTimestamp()
	if filter.End == 0 {
		filter.End = now
	}
	if filter.Start == 0 {
		filter.Start = filter.End - 7*24*60*60
	}
	if err != nil || page < 1 || page > 1000000 || size < 1 || size > 100 || filter.Start < 0 || filter.End < filter.Start ||
		filter.End > now || filter.End-filter.Start > 31*24*60*60 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	items, total, err := model.ListClientToolErrors(filter, (page-1)*size, size)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Failed to query logs"))
		return
	}
	common.ApiSuccess(c, common.PageInfo{Page: page, PageSize: size, Total: int(total), Items: items})
}
