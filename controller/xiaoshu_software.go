package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// Operators publish this small catalog independently of desktop releases.
// It contains installation metadata only, never accounts or relay credentials.
type xiaoshuPlatformSoftware struct {
	ID             int    `json:"id"`
	Platform       string `json:"platform"`
	Arch           string `json:"arch"`
	Label          string `json:"label"`
	Version        string `json:"version"`
	DownloadURL    string `json:"downloadUrl"`
	SHA256         string `json:"sha256"`
	FileSize       int64  `json:"fileSize"`
	Enabled        bool   `json:"enabled"`
	Latest         bool   `json:"latest"`
	RemindOnLaunch bool   `json:"remindOnLaunch"`
}

var xiaoshuSoftwareHash = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
var xiaoshuSoftwareVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func xiaoshuSoftwareCatalog() ([]xiaoshuPlatformSoftware, error) {
	file := strings.TrimSpace(os.Getenv("WORKBENCH_PLATFORM_SOFTWARE_FILE"))
	items := []xiaoshuPlatformSoftware{}
	if file == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, err
		}
		file = filepath.Join(filepath.Dir(executable), "workbench-platform-software.json")
		if _, err = os.Stat(file); os.IsNotExist(err) {
			return items, nil
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, fmt.Errorf("invalid software catalog size")
	}
	if err = common.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	versions, latest := map[string]bool{}, map[string]bool{}
	for i, item := range items {
		if !item.Enabled {
			continue
		}
		switch item.Platform {
		case "dd", "qn", "ali1688", "wxxd", "ks", "xhs", "pdd", "jd":
		default:
			return nil, fmt.Errorf("unsupported software platform")
		}
		if item.Arch != "win" && item.Arch != "arm" && item.Arch != "mac-x64" {
			return nil, fmt.Errorf("unsupported software architecture")
		}
		u, parseErr := url.Parse(item.DownloadURL)
		if parseErr != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
			!xiaoshuSoftwareVersion.MatchString(item.Version) || strings.HasSuffix(item.Version, ".") ||
			!xiaoshuSoftwareHash.MatchString(item.SHA256) || item.FileSize <= 0 {
			return nil, fmt.Errorf("invalid software package metadata")
		}
		key := item.Platform + ":" + item.Arch
		if versions[key+":"+item.Version] || (item.Latest && latest[key]) {
			return nil, fmt.Errorf("ambiguous software version")
		}
		versions[key+":"+item.Version] = true
		if item.Latest {
			latest[key] = true
		}
		if item.ID == 0 {
			items[i].ID = i + 1
		}
	}
	return items, nil
}

func XiaoshuPlatformSoftwareLatest(c *gin.Context) {
	items, err := xiaoshuSoftwareCatalog()
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "软件下载配置暂不可用，请联系管理员")
		return
	}
	for _, item := range items {
		if item.Enabled && item.Latest && item.Platform == c.Query("platform") && item.Arch == c.Query("arch") {
			c.JSON(http.StatusOK, item)
			return
		}
	}
	// The renderer treats null as "not published". A disabled object fails its
	// platform/architecture checks and incorrectly turns absence into an error.
	c.JSON(http.StatusOK, nil)
}

func XiaoshuPlatformSoftwareList(c *gin.Context) {
	arch := c.Query("arch")
	if arch == "" && c.Request.Method == http.MethodPost && c.Request.ContentLength != 0 {
		var filters []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := common.DecodeJson(c.Request.Body, &filters); err != nil {
			xiaoshuAuthError(c, http.StatusBadRequest, "软件下载筛选条件无效")
			return
		}
		for _, filter := range filters {
			if filter.Key == "arch" {
				arch = filter.Value
			}
		}
	}
	items, err := xiaoshuSoftwareCatalog()
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "软件下载配置暂不可用，请联系管理员")
		return
	}
	result := []xiaoshuPlatformSoftware{}
	for _, item := range items {
		if item.Enabled && (arch == "" || item.Arch == arch) && (c.Query("platform") == "" || item.Platform == c.Query("platform")) {
			result = append(result, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"list": result, "total": len(result), "currentPage": 1, "pageSize": len(result)})
}
