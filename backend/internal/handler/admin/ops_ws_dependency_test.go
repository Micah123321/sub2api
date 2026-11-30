package admin

import (
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOpsWSDependencyHandshakeKeepsTokenPrivate(t *testing.T) {
	serverErrors := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			serverErrors <- err
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		kind, body, err := conn.ReadMessage()
		if err == nil {
			err = conn.WriteMessage(kind, body)
		}
		serverErrors <- err
	}))
	defer server.Close()
	dialer := websocket.Dialer{Subprotocols: []string{"jwt.synthetic-fixture", "sub2api-admin"}, HandshakeTimeout: 3 * time.Second}
	headers := http.Header{"Origin": []string{server.URL}}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), headers)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.Equal(t, "sub2api-admin", conn.Subprotocol())
	require.Equal(t, "sub2api-admin", response.Header.Get("Sec-WebSocket-Protocol"))
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("fixture")))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, body, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, "fixture", string(body))
	require.NoError(t, <-serverErrors)
}
