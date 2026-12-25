package core

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
)

const (
	ToolWebSearch = "web_search"
	ToolWebFetch  = "web_fetch"
	// 限制解压后的单页大小和每次送入模型的字符数，长榜单按偏移量继续读取。
	maxWebBytes  = 8 << 20
	webPageRunes = 12000
)

func publicWebIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

// 在实际连接的地址上检查，避免重定向或二次解析绕过公网限制。
func checkPublicAddress(_, address string, _ syscall.RawConn) error {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !publicWebIP(endpoint.Addr()) {
		return errors.New("只能读取公网地址")
	}
	return nil
}

// 直连校验实际拨号地址。代理可以是本地服务，因此代理路径单独校验每一跳的目标主机。
type executorWebTransport struct {
	direct, proxied *http.Transport
}

func (t executorWebTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := http.ProxyFromEnvironment(req)
	if err != nil {
		return nil, err
	}
	if proxy == nil {
		return t.direct.RoundTrip(req)
	}
	ips, err := net.DefaultResolver.LookupNetIP(req.Context(), "ip", req.URL.Hostname())
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicWebIP(ip) {
			return nil, errors.New("只能读取公网地址")
		}
	}
	return t.proxied.RoundTrip(req)
}

var executorWebClient = &http.Client{
	// 避免无响应的站点长期占用管理会话。
	Timeout: 20 * time.Second,
	Transport: executorWebTransport{
		direct:  &http.Transport{DialContext: (&net.Dialer{Control: checkPublicAddress}).DialContext, IdleConnTimeout: time.Minute, ForceAttemptHTTP2: true},
		proxied: &http.Transport{Proxy: http.ProxyFromEnvironment, IdleConnTimeout: time.Minute, ForceAttemptHTTP2: true},
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.User != nil {
			return errors.New("网页重定向异常")
		}
		return nil
	},
}

func readExecutorURL(ctx context.Context, raw string) ([]byte, *url.URL, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(raw), nil)
	if err != nil || req.URL.Hostname() == "" || req.URL.User != nil || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return nil, nil, "", errors.New("请提供不含账号密码的 HTTP 或 HTTPS 网址")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MyAgent/1.0)")
	resp, err := executorWebClient.Do(req)
	if err != nil {
		return nil, nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, "", fmt.Errorf("读取网页失败：%s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBytes+1))
	if err != nil {
		return nil, nil, "", err
	}
	if len(data) > maxWebBytes {
		return nil, nil, "", errors.New("网页超过 8 MiB，请改用具体模型页或文档章节")
	}
	return data, resp.Request.URL, strings.ToLower(strings.Split(resp.Header.Get("Content-Type"), ";")[0]), nil
}

type webSearchTool struct{}

func (webSearchTool) Name() string { return ToolWebSearch }
func (webSearchTool) Description() string {
	return "通过 Bing 搜索公开资料，返回候选标题、网址与摘要。请用 web_fetch 核实原文。"
}
func (webSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"公开搜索关键词"}},"required":["query"],"additionalProperties":false}`)
}
func (webSearchTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Query string `json:"query"`
	}
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	q := strings.TrimSpace(in.Query)
	if q == "" {
		return "", errors.New("搜索关键词不能为空")
	}
	data, _, _, err := readExecutorURL(ctx, "https://www.bing.com/search?format=rss&q="+url.QueryEscape(q))
	if err != nil {
		return "", err
	}
	var feed struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(data, &feed); err != nil {
		return "", fmt.Errorf("无法解析搜索结果：%w", err)
	}
	if len(feed.Items) == 0 {
		return "", errors.New("搜索未返回结果，请调整关键词或直接读取官方网址")
	}
	out, err := json.Marshal(feed.Items[:min(10, len(feed.Items))])
	return string(out), err
}

type webFetchTool struct{}

func (webFetchTool) Name() string { return ToolWebFetch }
func (webFetchTool) Description() string {
	return "读取公开网页、文档、表格或 JSON 的文本内容，不运行网页脚本。截断时用返回的 offset 继续。"
}
func (webFetchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"offset":{"type":"integer","minimum":0,"description":"起始字符位置，默认 0"}},"required":["url"],"additionalProperties":false}`)
}
func (webFetchTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		URL    string `json:"url"`
		Offset int    `json:"offset"`
	}
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	data, final, kind, err := readExecutorURL(ctx, in.URL)
	if err != nil {
		return "", err
	}
	text := string(data)
	switch {
	case kind == "text/html" || kind == "application/xhtml+xml":
		text, err = executorPageText(text, final)
		if err != nil {
			return "", err
		}
	case !strings.HasPrefix(kind, "text/") && kind != "application/json" && !strings.HasSuffix(kind, "+json") && kind != "application/xml":
		return "", fmt.Errorf("无法读取内容类型 %q，请选择网页或文本链接", kind)
	}
	content := []rune(strings.TrimSpace(text))
	if len(content) == 0 {
		return "", errors.New("未读取到正文，页面可能依赖脚本渲染")
	}
	if in.Offset < 0 || in.Offset >= len(content) {
		return "", fmt.Errorf("起始位置超出正文范围，共 %d 字符", len(content))
	}
	end := min(in.Offset+webPageRunes, len(content))
	result := final.String() + "\n" + string(content[in.Offset:end])
	if end < len(content) {
		result += fmt.Sprintf("\n继续读取 offset=%d", end)
	}
	return result, nil
}

// 保留表格行列、代码块和文档链接，避免把相邻模型的分数拼成一个数字。
func executorPageText(body string, base *url.URL) (string, error) {
	root, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var visit func(*html.Node, bool)
	visit = func(n *html.Node, pre bool) {
		if n.Type == html.TextNode {
			if pre {
				out.WriteString(n.Data)
			} else if words := strings.Fields(n.Data); len(words) > 0 {
				out.WriteString(strings.Join(words, " "))
				out.WriteByte(' ')
			}
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "svg", "template", "iframe":
				return
			case "pre":
				pre = true
			case "br", "tr", "p", "li", "h1", "h2", "h3", "h4", "div":
				out.WriteByte('\n')
			case "td", "th":
				out.WriteByte('\t')
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child, pre)
		}
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key != "href" || a.Val == "" || strings.HasPrefix(a.Val, "#") {
					continue
				}
				if link, err := base.Parse(a.Val); err == nil && (link.Scheme == "https" || link.Scheme == "http") {
					fmt.Fprintf(&out, "<%s> ", link)
				}
			}
		}
	}
	visit(root, false)
	return out.String(), nil
}
