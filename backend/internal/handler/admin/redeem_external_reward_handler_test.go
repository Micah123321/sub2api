package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestExternalRewardHandlerValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &RedeemHandler{redeemService: &service.RedeemService{}}
	for _, body := range []string{
		`{}`, `{"external_ref":"x","amount_usd":1}`, `{"external_ref":"x","amount_usd":"1.001"}`,
		`{"external_ref":"x","amount_usd":"1","user_id":2}`, `{"external_ref":"../x","amount_usd":"1"}`,
		`{"external_ref":"x","amount_usd":"1"} {}`,
		`{"external_ref":"` + strings.Repeat("x", 5000) + `","amount_usd":"1"}`,
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		h.IssueExternalReward(c)
		require.Equal(t, 400, w.Code, body)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Params = gin.Params{{Key: "external_ref", Value: "valid:ref"}}
	(&RedeemHandler{}).GetExternalReward(c)
	require.Equal(t, 503, w.Code)
}
func TestExternalRewardHandlerDoesNotLogDriverSecrets(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	externalRewardError(c, errors.New("driver failed row TEST-SECRET-CODE"))
	require.Equal(t, 500, w.Code)
	require.NotContains(t, w.Body.String(), "TEST-SECRET-CODE")
	require.Empty(t, output.String())
	// A business conflict keeps the HTTP contract and also does not enter internal-error logging.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", io.NopCloser(strings.NewReader("")))
	externalRewardError(c, service.ErrExternalRewardConflict)
	require.Equal(t, 409, w.Code)
}

type externalRewardExpirationRepoStub struct {
	service.RedeemCodeRepository
	calls int
	out   *service.ExternalReward
	err   error
}

func (r *externalRewardExpirationRepoStub) ExpireExternalReward(_ context.Context, ref string) (*service.ExternalReward, error) {
	r.calls++
	return r.out, r.err
}
func TestExternalRewardHandlerExpiration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := &service.ExternalReward{ExternalRef: "valid:ref", ID: 7, Code: "TEST-FIXTURE", Type: "balance", Value: 1.23, Status: "expired"}
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"expired", nil, 200}, {"used", service.ErrRedeemCodeUsed, 409}, {"missing", service.ErrRedeemCodeNotFound, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &externalRewardExpirationRepoStub{out: fixture, err: tc.err}
			h := NewRedeemHandler(nil, service.NewRedeemService(repo, nil, nil, nil, nil, nil, nil, nil))
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/external-rewards/valid:ref/expire", nil)
			c.Params = gin.Params{{Key: "external_ref", Value: "valid:ref"}}
			h.ExpireExternalReward(c)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.Equal(t, 1, repo.calls)
			if tc.err == nil {
				var envelope struct {
					Code int
					Data service.ExternalReward
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
				require.Zero(t, envelope.Code)
				require.Equal(t, *fixture, envelope.Data)
			}
		})
	}
}
func TestExternalRewardHandlerExpirationValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		body, query, ref string
		status           int
	}{
		{"{}", "", "valid:ref", 400}, {"null", "", "valid:ref", 400}, {" ", "", "valid:ref", 400},
		{"{\"amount_usd\":\"1\"}", "", "valid:ref", 400}, {strings.Repeat("x", 5000), "", "valid:ref", 400},
		{"", "?amount_usd=1", "valid:ref", 400}, {"", "?amount_usd=%ZZ", "valid:ref", 400}, {"", "", "../x", 400}, {"", "", "valid:ref", 503},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/expire"+tc.query, strings.NewReader(tc.body))
		c.Params = gin.Params{{Key: "external_ref", Value: tc.ref}}
		(&RedeemHandler{redeemService: &service.RedeemService{}}).ExpireExternalReward(c)
		require.Equal(t, tc.status, w.Code)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/expire", nil)
	(&RedeemHandler{}).ExpireExternalReward(c)
	require.Equal(t, 503, w.Code)
}
