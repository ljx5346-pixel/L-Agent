package raccoon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func makeTestJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	rawPayload, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(rawPayload)
	return header + "." + payload + ".signature"
}

func TestBuildAuthorizeURL(t *testing.T) {
	state := strings.Repeat("a", 64)
	rawURL, err := buildAuthorizeURL(18080, state)
	if err != nil {
		t.Fatalf("buildAuthorizeURL unexpected error: %v", err)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("url.Parse failed: %v", err)
	}
	if parsed.Scheme != "https" || parsed.Host != "xiaohuanxiong.com" || parsed.Path != "/authorize" {
		t.Fatalf("unexpected base URL: %s", rawURL)
	}
	q := parsed.Query()
	if q.Get("login_source") != "desktop" ||
		q.Get("appname") != authorizeAppName ||
		q.Get("desktop_callback") != "loopback" ||
		q.Get("redirect") != "http://127.0.0.1:18080/auth/callback" ||
		q.Get("state") != state {
		t.Fatalf("unexpected query params: %v", q)
	}

	if _, err := buildAuthorizeURL(80, state); err == nil {
		t.Fatal("expected error for port < 1024")
	}
	if _, err := buildAuthorizeURL(18080, "short-state"); err == nil {
		t.Fatal("expected error for invalid state")
	}
}

func TestAuthorizeReceiverIgnoresStrayRequestsAndConsumesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	receiver, err := startAuthorizeReceiver(ctx, 0)
	if err != nil {
		t.Fatalf("startAuthorizeReceiver failed: %v", err)
	}
	defer func() { _ = receiver.Close() }()

	base := "http://127.0.0.1:" + itoa(receiver.port)
	client := &http.Client{Timeout: 2 * time.Second}

	// 1. 模拟浏览器自动请求 /favicon.ico：应回 400 且不能中断等待。
	resp, err := client.Get(base + "/favicon.ico")
	if err != nil {
		t.Fatalf("favicon request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for /favicon.ico, got %d", resp.StatusCode)
	}

	// 2. state 不匹配：回 400 且不中断等待。
	resp, err = client.Get(base + "/auth/callback?code=abc&state=" + strings.Repeat("b", 64))
	if err != nil {
		t.Fatalf("bad state request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad state, got %d", resp.StatusCode)
	}

	// 3. 伪造 Origin：回 400 且不中断等待。
	req, _ := http.NewRequest(http.MethodGet, base+"/auth/callback?code=abc&state="+receiver.state, nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("bad origin request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad origin, got %d", resp.StatusCode)
	}

	// 4. 真实回调到达：回 200 并成功投递 code。
	resp, err = client.Get(base + "/auth/callback?code=auth-code-123&state=" + receiver.state)
	if err != nil {
		t.Fatalf("valid callback failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid callback, got %d", resp.StatusCode)
	}

	// 5. 重放回调：回 409 used。
	resp, err = client.Get(base + "/auth/callback?code=auth-code-456&state=" + receiver.state)
	if err != nil {
		t.Fatalf("replay callback failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for replay callback, got %d", resp.StatusCode)
	}

	result, err := receiver.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if result.Code != "auth-code-123" {
		t.Fatalf("expected code auth-code-123, got %q", result.Code)
	}
}

func TestProviderLoginUsesBrowserAuthorizeWithIAMToken(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	iamToken := makeTestJWT(map[string]any{
		"iss": iamIssuer,
		"sub": "user-42",
		"exp": now.Add(24 * time.Hour).Unix(),
	})

	var sawQrEndpoint bool
	var sawConfirm bool
	var sawExchange bool

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case iamPrefix + iamQrCreatePath:
				sawQrEndpoint = true
				return jsonResponse(http.StatusOK, `{"code":"OK","data":{"qrcode_code":"qr-1","scan_path":"/login/mp"}}`), nil
			case authPrefix + "/login_with_authorization_code":
				sawExchange = true
				return jsonResponse(http.StatusOK, `{"code":0,"data":{"access_token":"`+iamToken+`","office_identity":"personal"}}`), nil
			case authPrefix + iamConfirmPath:
				sawConfirm = true
				return jsonResponse(http.StatusOK, `{"code":0,"data":{}}`), nil
			case authPrefix + userInfoPath:
				return jsonResponse(http.StatusOK, `{"code":0,"data":{"id":"user-42","name":"RaccoonTest","phone":"13800138000","office_identity":"personal"}}`), nil
			case desktopPrefix + loginRewardPath:
				return jsonResponse(http.StatusOK, `{"code":0,"data":{"granted":false}}`), nil
			case officePrefix + settingInfoPath:
				return jsonResponse(http.StatusOK, `{"code":0,"data":{}}`), nil
			case pointsPrefix + balancePath:
				return jsonResponse(http.StatusOK, `{"code":0,"data":{"available_points":3300,"reward_points":3000,"daily_points":300}}`), nil
			default:
				return jsonResponse(http.StatusNotFound, `{"code":404}`), nil
			}
		}),
	}

	p := NewProvider(Options{
		HTTPClient:   httpClient,
		Now:          func() time.Time { return now },
		LoginTimeout: 5 * time.Second,
		OpenBrowser: func(rawURL string) error {
			parsed, err := url.Parse(rawURL)
			if err != nil {
				return err
			}
			redirectURL := parsed.Query().Get("redirect")
			state := parsed.Query().Get("state")
			go func() {
				cbClient := &http.Client{Timeout: 2 * time.Second}
				// 先打一个 /favicon.ico，确保不会打断登录。
				if u, parseErr := url.Parse(redirectURL); parseErr == nil {
					if r, getErr := cbClient.Get("http://" + u.Host + "/favicon.ico"); getErr == nil {
						_ = r.Body.Close()
					}
				}
				if r, getErr := cbClient.Get(redirectURL + "?code=test-auth-code&state=" + state); getErr == nil {
					_ = r.Body.Close()
				}
			}()
			return nil
		},
	})

	var steps []core.LoginProgress
	result, err := p.Login(context.Background(), func(progress core.LoginProgress) {
		steps = append(steps, progress)
	})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if sawQrEndpoint {
		t.Fatal("Login should not call deprecated /api/iam/v1/auth/mp/qrcode endpoint")
	}
	if !sawExchange {
		t.Fatal("Login did not call /login_with_authorization_code")
	}
	if !sawConfirm {
		t.Fatal("Login did not call /iam/confirm for IAM token")
	}
	if result.Refreshable {
		t.Fatal("IAM token without refresh_token should have Refreshable=false")
	}
	if result.Nickname != "RaccoonTest（8000）" {
		t.Fatalf("unexpected nickname: %q", result.Nickname)
	}
	if result.Quota == nil || result.Quota.Remaining != 3300 {
		t.Fatalf("unexpected quota: %+v", result.Quota)
	}
	if len(steps) == 0 {
		t.Fatal("expected login progress events")
	}
	for _, s := range steps {
		if s.QRData != "" {
			t.Fatalf("expected no deprecated QRData, got %q", s.QRData)
		}
	}
}

func TestExchangeAuthorizeCodeValidation(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	t.Run("rejects invalid IAM issuer", func(t *testing.T) {
		badIAM := makeTestJWT(map[string]any{
			"iss": "evil.example/iam",
			"sub": "user-1",
			"exp": now.Add(time.Hour).Unix(),
		})
		p := NewProvider(Options{
			Now: func() time.Time { return now },
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return jsonResponse(http.StatusOK, `{"code":0,"data":{"access_token":"`+badIAM+`"}}`), nil
				}),
			},
		})
		if _, err := p.exchangeAuthorizeCode(context.Background(), "code-1"); err == nil {
			t.Fatal("expected error for invalid IAM issuer")
		}
	})

	t.Run("rejects legacy token without refresh_token", func(t *testing.T) {
		legacy := makeTestJWT(map[string]any{
			"iss": "xiaohuanxiong.com",
			"sub": "user-1",
			"exp": now.Add(time.Hour).Unix(),
		})
		p := NewProvider(Options{
			Now: func() time.Time { return now },
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return jsonResponse(http.StatusOK, `{"code":0,"data":{"access_token":"`+legacy+`"}}`), nil
				}),
			},
		})
		if _, err := p.exchangeAuthorizeCode(context.Background(), "code-2"); err == nil {
			t.Fatal("expected error for legacy token missing refresh_token")
		}
	})

	t.Run("accepts legacy token with refresh_token", func(t *testing.T) {
		legacy := makeTestJWT(map[string]any{
			"iss": "xiaohuanxiong.com",
			"sub": "user-1",
			"exp": now.Add(time.Hour).Unix(),
		})
		p := NewProvider(Options{
			Now: func() time.Time { return now },
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return jsonResponse(http.StatusOK, `{"code":0,"data":{"access_token":"`+legacy+`","refresh_token":"rt-1"}}`), nil
				}),
			},
		})
		cred, err := p.exchangeAuthorizeCode(context.Background(), "code-3")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !cred.isRefreshable() {
			t.Fatal("expected refreshable credential")
		}
	})
}
