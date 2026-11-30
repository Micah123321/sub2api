package admin

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountHandlerListPerPageAndGzip(t *testing.T) {
	for _, lite := range []bool{false, true} {
		t.Run(strconv.FormatBool(lite), func(t *testing.T) {
			router, svc := setupAccountListRouter()
			svc.accounts = make([]service.Account, 205)
			for i := range svc.accounts {
				svc.accounts[i] = service.Account{ID: int64(i + 1), Name: "account-" + strconv.Itoa(i+1),
					Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
					Extra: map[string]any{"description": strings.Repeat("account metadata ", 30)}}
			}
			path := "/api/v1/admin/accounts?per_page=100&page=2&lite=" + strconv.FormatBool(lite)
			request := func(encoding, tag string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				rec.Header().Add("Vary", "Origin")
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Accept-Encoding", encoding)
				if tag != "" {
					req.Header.Set("If-None-Match", tag)
				}
				router.ServeHTTP(rec, req)
				return rec
			}
			plain := request("identity", "")
			require.Equal(t, http.StatusOK, plain.Code)
			var payload struct {
				Data struct {
					Items    []struct{ ID int64 }
					PageSize int `json:"page_size"`
					Pages    int
					Total    int
				}
			}
			require.NoError(t, json.Unmarshal(plain.Body.Bytes(), &payload))
			require.Equal(t, 100, payload.Data.PageSize)
			require.Equal(t, 3, payload.Data.Pages)
			require.Equal(t, 205, payload.Data.Total)
			require.Len(t, payload.Data.Items, 100)
			require.Equal(t, int64(101), payload.Data.Items[0].ID)
			require.Equal(t, int64(200), payload.Data.Items[99].ID)

			compressed := request("gzip", "")
			require.Equal(t, http.StatusOK, compressed.Code)
			require.Equal(t, "gzip", compressed.Header().Get("Content-Encoding"))
			reader, err := gzip.NewReader(bytes.NewReader(compressed.Body.Bytes()))
			require.NoError(t, err)
			decoded, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, reader.Close())
			require.Equal(t, plain.Body.Bytes(), decoded)
			require.Less(t, compressed.Body.Len(), plain.Body.Len())
			tag := compressed.Header().Get("ETag")
			require.True(t, strings.HasPrefix(tag, "W/"))
			require.Equal(t, tag, plain.Header().Get("ETag"))
			for _, encoding := range []string{"identity", "gzip"} {
				for _, candidate := range []string{tag, strings.TrimPrefix(tag, "W/")} {
					cached := request(encoding, candidate)
					require.Equal(t, http.StatusNotModified, cached.Code)
					require.Empty(t, cached.Body.Bytes())
					require.Empty(t, cached.Header().Get("Content-Encoding"))
					vary := strings.Join(cached.Header().Values("Vary"), ",")
					for _, token := range []string{"Origin", "If-None-Match", "Accept-Encoding"} {
						require.Contains(t, vary, token)
					}
				}
			}
		})
	}
}
