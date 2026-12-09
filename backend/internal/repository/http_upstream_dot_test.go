package repository

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
	"time"
)

func TestOpenAIDotIndependentConnectionPools(t *testing.T) {
	s := NewHTTPUpstream(nil).(*httpUpstreamService)
	a, err := s.getClientEntry("", 71, 1, service.HTTPUpstreamProfileDotStream, false, false)
	require.NoError(t, err)
	b, err := s.getClientEntry("", 71, 1, service.HTTPUpstreamProfileDotControl, false, false)
	require.NoError(t, err)
	require.NotSame(t, a, b)
	require.NotSame(t, a.client.Transport, b.client.Transport)
	require.Equal(t, 45*time.Second, a.client.Transport.(*http.Transport).ResponseHeaderTimeout)
	ctx := service.WithHTTPUpstreamProfile(context.Background(), service.HTTPUpstreamProfileDotControl)
	require.Equal(t, service.HTTPUpstreamProfileDotControl, service.HTTPUpstreamProfileFromContext(ctx))
}
