package response

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type compressedRecorder struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *compressedRecorder) Write(body []byte) (int, error) {
	w.writes++
	return w.ResponseRecorder.Write(body)
}

func recordCompressedPagination(items any, total int64, page, size int, encodings []string, headers http.Header, compressed bool) *compressedRecorder {
	w := &compressedRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/accounts", nil)
	for _, encoding := range encodings {
		c.Request.Header.Add("Accept-Encoding", encoding)
	}
	for key, values := range headers {
		w.Header()[key] = append([]string(nil), values...)
	}
	if compressed {
		PaginatedWithGzip(c, items, total, page, size)
	} else {
		Paginated(c, items, total, page, size)
	}
	return w
}

func checkCompressedBody(t *testing.T, got, original *compressedRecorder, wantGzip bool) {
	t.Helper()
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "application/json;charset=utf-8" {
		t.Fatalf("status/content type: %d %q", got.Code, got.Header().Get("Content-Type"))
	}
	if got.writes != 1 {
		t.Fatalf("body writes = %d, want 1", got.writes)
	}
	body := got.Body.Bytes()
	if wantGzip {
		if got.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("encoding = %q, want gzip", got.Header().Get("Content-Encoding"))
		}
		if len(body) >= original.Body.Len() {
			t.Fatalf("gzip size %d did not shrink original size %d", len(body), original.Body.Len())
		}
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		body, err = io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	} else if got.Header().Get("Content-Encoding") == "gzip" {
		t.Fatal("unexpected gzip encoding")
	}
	if !bytes.Equal(body, original.Body.Bytes()) {
		t.Fatalf("response differs from Paginated: got %d bytes, want %d", len(body), original.Body.Len())
	}
}

func TestPaginatedWithGzipNegotiation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	items := []string{strings.Repeat("account<&>\"", 1024)}
	original := recordCompressedPagination(items, 41, 2, 20, nil, nil, false)
	tests := []struct {
		name      string
		encodings []string
		gzip      bool
	}{
		{"absent", nil, false},
		{"empty", []string{""}, false},
		{"unsupported", []string{"br, deflate"}, false},
		{"identity", []string{"identity"}, false},
		{"identity_zero", []string{"identity;q=0"}, false},
		{"token_boundary", []string{"xgzip, gzip-extra"}, false},
		{"gzip", []string{"gzip"}, true},
		{"one", []string{"gzip;q=1.000"}, true},
		{"fraction", []string{"gzip;q=0.001"}, true},
		{"case_whitespace", []string{" BR , GZiP ; Q = 0.5 "}, true},
		{"identity_preference", []string{"identity;q=1, gzip;q=0.1"}, true},
		{"zero", []string{"gzip;q=0"}, false},
		{"zero_decimal", []string{"gzip;q=0.000"}, false},
		{"wildcard", []string{"*"}, true},
		{"wildcard_fraction", []string{"br, *;q=0.4"}, true},
		{"wildcard_zero", []string{"*;q=0"}, false},
		{"explicit_zero", []string{"*;q=1, gzip;q=0"}, false},
		{"explicit_zero_reversed", []string{"gzip;q=0, *;q=1"}, false},
		{"explicit_positive", []string{"*;q=0, gzip;q=0.2"}, true},
		{"multiple_lines", []string{"*;q=1", "gzip;q=0"}, false},
		{"multiple_lines_positive", []string{"br", "gzip"}, true},
		{"negative", []string{"gzip;q=-0.1"}, false},
		{"too_large", []string{"gzip;q=1.001"}, false},
		{"nan", []string{"gzip;q=NaN"}, false},
		{"infinity", []string{"gzip;q=Inf"}, false},
		{"empty_quality", []string{"gzip;q="}, false},
		{"text_quality", []string{"gzip;q=bad"}, false},
		{"exponent", []string{"gzip;q=1e-1"}, false},
		{"missing_integer", []string{"gzip;q=.5"}, false},
		{"excess_precision", []string{"gzip;q=0.0001"}, false},
		{"invalid_explicit_overrides_wildcard", []string{"*;q=1, gzip;q=bad"}, false},
		{"duplicate_quality", []string{"gzip;q=0;q=1"}, false},
		{"duplicate_coding_zero", []string{"gzip;q=0, gzip;q=1"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := recordCompressedPagination(items, 41, 2, 20, tt.encodings, nil, true)
			checkCompressedBody(t, got, original, tt.gzip)
			if got.Header().Get("Vary") != "Accept-Encoding" {
				t.Fatalf("Vary = %q", got.Header().Values("Vary"))
			}
		})
	}
}

func TestPaginatedWithGzipPaginationAndThreshold(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name       string
		items      any
		total      int64
		page, size int
	}{
		{"nil", nil, 0, 1, 20},
		{"empty", []string{}, 0, 1, 20},
		{"partial_page", []string{"<>&"}, 41, 2, 20},
		{"negative_total", []string{}, -4, -2, 20},
		{"zero_size", nil, 0, 1, 0},
		{"negative_size", nil, 41, 1, -20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			original := recordCompressedPagination(tt.items, tt.total, tt.page, tt.size, nil, nil, false)
			got := recordCompressedPagination(tt.items, tt.total, tt.page, tt.size, []string{"gzip"}, nil, true)
			checkCompressedBody(t, got, original, false)
		})
	}
	empty := recordCompressedPagination("", 1, 1, 20, nil, nil, false)
	for _, size := range []int{1023, 1024, 1025} {
		items := strings.Repeat("x", size-empty.Body.Len())
		original := recordCompressedPagination(items, 1, 1, 20, nil, nil, false)
		if original.Body.Len() != size {
			t.Fatalf("fixture size = %d, want %d", original.Body.Len(), size)
		}
		got := recordCompressedPagination(items, 1, 1, 20, []string{"gzip"}, nil, true)
		checkCompressedBody(t, got, original, size > 1024)
	}
}

func TestPaginatedWithGzipExistingEncodingAndVary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	items := strings.Repeat("account", 1024)
	original := recordCompressedPagination(items, 1, 1, 20, nil, nil, false)
	for _, encoding := range []string{"br", "identity", ""} {
		headers := http.Header{"Content-Encoding": {encoding}, "Etag": {"unchanged"}}
		got := recordCompressedPagination(items, 1, 1, 20, []string{"gzip"}, headers, true)
		checkCompressedBody(t, got, original, false)
		if got.Header().Get("Content-Encoding") != encoding || got.Header().Get("Etag") != "unchanged" {
			t.Fatalf("existing headers changed: %v", got.Header())
		}
	}
	for _, tt := range []struct {
		before, after []string
	}{
		{nil, []string{"Accept-Encoding"}},
		{[]string{"If-None-Match"}, []string{"If-None-Match", "Accept-Encoding"}},
		{[]string{"Origin", "If-None-Match"}, []string{"Origin", "If-None-Match", "Accept-Encoding"}},
		{[]string{"If-None-Match, accept-encoding"}, []string{"If-None-Match, accept-encoding"}},
		{[]string{"*"}, []string{"*"}},
		{[]string{"Origin", " * "}, []string{"Origin", " * "}},
	} {
		headers := http.Header{"Etag": {"unchanged"}}
		if tt.before != nil {
			headers["Vary"] = tt.before
		}
		got := recordCompressedPagination(items, 1, 1, 20, []string{"gzip"}, headers, true)
		checkCompressedBody(t, got, original, true)
		if !reflect.DeepEqual(got.Header().Values("Vary"), tt.after) || got.Header().Get("Etag") != "unchanged" {
			t.Fatalf("headers = %v, want Vary %v and unchanged ETag", got.Header(), tt.after)
		}
	}
}

type compressedMarshalFailure struct{}

func (compressedMarshalFailure) MarshalJSON() ([]byte, error) {
	return nil, errors.New("private serialization detail")
}

func TestPaginatedWithGzipSerializationFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	for _, items := range []any{compressedMarshalFailure{}, make(chan int)} {
		got := recordCompressedPagination(items, 1, 1, 20, []string{"gzip"}, nil, true)
		expected := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(expected)
		ErrorFrom(c, errors.New("private serialization detail"))
		if got.Code != http.StatusInternalServerError || !bytes.Equal(got.Body.Bytes(), expected.Body.Bytes()) {
			t.Fatalf("error response = %d %s; want standard internal error", got.Code, got.Body)
		}
		if got.writes != 1 || got.Header().Get("Content-Encoding") != "" || got.Header().Get("Content-Type") != "application/json;charset=utf-8" {
			t.Fatalf("unexpected error write/headers: %d %v", got.writes, got.Header())
		}
	}
	if !strings.Contains(logs.String(), "[ERROR] GET /accounts") || !strings.Contains(logs.String(), "private serialization detail") {
		t.Fatalf("missing package-style error log: %s", logs.String())
	}
}

func TestPaginatedWithGzipExpansionUsesIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// RawMessage preserves JSON string bytes, including non-UTF-8 input accepted by encoding/json.
	random := rand.New(rand.NewSource(7))
	raw := make([]byte, 1002)
	raw[0], raw[len(raw)-1] = '"', '"'
	for i := 1; i < len(raw)-1; i++ {
		for {
			value := byte(32 + random.Intn(224))
			if value != '"' && value != '\\' {
				raw[i] = value
				break
			}
		}
	}
	items := json.RawMessage(raw)
	original := recordCompressedPagination(items, 1, 1, 20, nil, nil, false)
	var trial bytes.Buffer
	writer, err := gzip.NewWriterLevel(&trial, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(original.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if original.Body.Len() <= 1024 || trial.Len() < original.Body.Len() {
		t.Fatalf("fixture must expand above threshold: original=%d gzip=%d", original.Body.Len(), trial.Len())
	}
	got := recordCompressedPagination(items, 1, 1, 20, []string{"gzip"}, nil, true)
	checkCompressedBody(t, got, original, false)
}
