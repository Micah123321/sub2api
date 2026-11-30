package response

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
)

const compressedJSONContentType = "application/json;charset=utf-8"

// PaginatedWithGzip writes the Paginated envelope, compressing only when useful.
func PaginatedWithGzip(c *gin.Context, items any, total int64, page, pageSize int) {
	pages := int(math.Ceil(float64(total) / float64(pageSize)))
	if pages < 1 {
		pages = 1
	}
	body, err := json.Marshal(Response{
		Code: 0, Message: "success",
		Data: PaginatedData{Items: items, Total: total, Page: page, PageSize: pageSize, Pages: pages},
	})
	if err != nil {
		if c.Request != nil {
			log.Printf("[ERROR] %s %s\n  Error: %s", c.Request.Method, c.Request.URL.Path, logredact.RedactText(err.Error()))
		}
		body, _ = json.Marshal(Response{Code: http.StatusInternalServerError, Message: infraerrors.UnknownMessage})
		c.Data(http.StatusInternalServerError, compressedJSONContentType, body)
		return
	}

	// The encoded body can differ in length from a value set by earlier middleware.
	c.Writer.Header().Del("Content-Length")
	addGzipVary(c.Writer.Header())
	if len(body) > 1024 && len(c.Writer.Header().Values("Content-Encoding")) == 0 && c.Request != nil && acceptsGzip(c.Request.Header.Values("Accept-Encoding")) {
		var compressed bytes.Buffer
		writer, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
		if err == nil {
			_, writeErr := writer.Write(body)
			closeErr := writer.Close()
			if writeErr == nil && closeErr == nil && compressed.Len() < len(body) {
				body = compressed.Bytes()
				c.Header("Content-Encoding", "gzip")
			}
		}
	}
	c.Data(http.StatusOK, compressedJSONContentType, body)
}

func addGzipVary(header http.Header) {
	for _, line := range header.Values("Vary") {
		for _, token := range strings.Split(line, ",") {
			if token = strings.TrimSpace(token); token == "*" || strings.EqualFold(token, "Accept-Encoding") {
				return
			}
		}
	}
	header.Add("Vary", "Accept-Encoding")
}

func acceptsGzip(lines []string) bool {
	gzipSeen, gzipAllowed, wildcardSeen, wildcardAllowed := false, true, false, true
	for _, line := range lines {
		for _, entry := range strings.Split(line, ",") {
			parts := strings.Split(entry, ";")
			coding := strings.TrimSpace(parts[0])
			if !strings.EqualFold(coding, "gzip") && coding != "*" {
				continue
			}
			allowed, qualitySeen := true, false
			for _, parameter := range parts[1:] {
				name, value, ok := strings.Cut(parameter, "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") || qualitySeen {
					allowed = false
					break
				}
				qualitySeen = true
				allowed = positiveGzipQuality(strings.TrimSpace(value))
			}
			// Conflicting duplicate entries disable compression; explicit gzip overrides *.
			if strings.EqualFold(coding, "gzip") {
				gzipSeen, gzipAllowed = true, gzipAllowed && allowed
			} else {
				wildcardSeen, wildcardAllowed = true, wildcardAllowed && allowed
			}
		}
	}
	if gzipSeen {
		return gzipAllowed
	}
	return wildcardSeen && wildcardAllowed
}

func positiveGzipQuality(value string) bool {
	// HTTP qvalues have at most three decimal places; 1 permits only zeroes.
	if len(value) == 0 || (value[0] != '0' && value[0] != '1') {
		return false
	}
	positive := value[0] == '1'
	if len(value) == 1 {
		return positive
	}
	if len(value) > 5 || value[1] != '.' {
		return false
	}
	for _, digit := range value[2:] {
		if digit < '0' || digit > '9' || (value[0] == '1' && digit != '0') {
			return false
		}
		positive = positive || digit != '0'
	}
	return positive
}
