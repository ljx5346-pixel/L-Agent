package desktop

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBridgeRejectsForeignCallers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	b := &bridge{ln: ln, token: "secret", baseURL: "http://" + ln.Addr().String()}
	h := b.requireLoopbackHost(http.HandlerFunc(b.handleBootstrap))

	for name, tc := range map[string]struct {
		host, origin, token string
		want                int
	}{
		"DNS 重绑定": {host: "evil.example:80", token: "secret", want: http.StatusForbidden},
		"外部来源":    {host: ln.Addr().String(), origin: "http://evil.example", token: "secret", want: http.StatusForbidden},
		"缺少令牌":    {host: ln.Addr().String(), want: http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.token != "" {
			r.Header.Set(tokenHeaderName, tc.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: 状态 %d，期望 %d", name, w.Code, tc.want)
		}
	}
}
