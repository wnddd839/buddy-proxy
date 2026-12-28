package httputil

import (
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// AdminMutationAllowed 拒绝浏览器跨站发起的管理台写操作。
//
// 判定顺序：
//  1. GET/HEAD/OPTIONS 直接放行（只读/预检）。
//  2. Sec-Fetch-Site 若存在只接受 same-origin；cross-site / same-site / none 一律拒绝。
//  3. Origin 或 Referer 存在时必须与请求 Host（或显式配置的公网源）一致。
//  4. 两者都缺失时只允许本地回环（CLI/curl）、带 Sec-Fetch-Site: same-origin 的同源浏览器请求，
//     或使用非环境凭证 Bearer 的调用；带 Basic 认证的跨站浏览器请求无法通过。
//
// 不信任客户端可伪造的 X-Forwarded-Host；反向代理改写 Host 时应配置
// CODEBUDDY_PROXY_PUBLIC_BASE_URL（经 AdminMutationAllowedFor 传入）。
func AdminMutationAllowed(r *http.Request) bool {
	return AdminMutationAllowedFor(r, "")
}

// AdminMutationAllowedFor 在 AdminMutationAllowed 基础上额外接受 publicBaseURL 的源。
func AdminMutationAllowedFor(r *http.Request, publicBaseURL string) bool {
	if r == nil {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return adminRequestProvenanceAllowed(r, publicBaseURL)
}

// AdminSideEffectAllowed / AdminSideEffectAllowedFor 用于带副作用的 GET
// （fresh=1 回源、编目拉取、规则同步写盘等）：不让跨站 <img>/<link>/导航
// 触发上游调用或写盘，同时保留同源浏览器、Bearer CLI 与本地回环调用。
func AdminSideEffectAllowed(r *http.Request) bool {
	return AdminSideEffectAllowedFor(r, "")
}

func AdminSideEffectAllowedFor(r *http.Request, publicBaseURL string) bool {
	if r == nil {
		return false
	}
	return adminRequestProvenanceAllowed(r, publicBaseURL)
}

func adminRequestProvenanceAllowed(r *http.Request, publicBaseURL string) bool {
	fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if fetchSite != "" && fetchSite != "same-origin" {
		return false
	}

	hosts := adminAllowedHosts(r, publicBaseURL)
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if strings.EqualFold(origin, "null") {
			return false
		}
		return hostMatchesAny(origin, hosts)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		return hostMatchesAny(referer, hosts)
	}

	// Origin 与 Referer 同时缺失：不再默认放行。
	if fetchSite == "same-origin" {
		return true
	}
	if isLoopbackHost(r.Host) {
		return true
	}
	// Bearer 令牌不会被浏览器自动附带（Basic 会），因此显式 Bearer 调用
	// 不构成 CSRF 面。Basic CLI 发出 application/json 写请求时，跨站浏览器
	// 表单无法携带该 Content-Type（fetch 会触发 CORS 预检），因此可安全放行；
	// 其它 Content-Type（表单/text/plain）仍要求同源源信息。
	if _, _, basic := r.BasicAuth(); basic {
		return isJSONContentType(r)
	}
	if BearerToken(r) != "" {
		return true
	}
	return false
}

func isJSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
	if err != nil {
		return false
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func adminAllowedHosts(r *http.Request, publicBaseURL string) []string {
	hosts := make([]string, 0, 2)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range hosts {
			if hostEqual(existing, value) {
				return
			}
		}
		hosts = append(hosts, value)
	}
	add(r.Host)
	if base := strings.TrimSpace(publicBaseURL); base != "" {
		if u, err := url.Parse(base); err == nil && u.Host != "" {
			add(u.Host)
		} else {
			add(base)
		}
	}
	return hosts
}

func hostMatchesAny(raw string, hosts []string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return false
	}
	for _, host := range hosts {
		if hostEqual(u.Host, host) {
			return true
		}
	}
	return false
}

func hostEqual(a, b string) bool {
	return strings.EqualFold(normalizeHost(a), normalizeHost(b))
}

func normalizeHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	switch {
	case strings.HasSuffix(host, ":80"):
		host = strings.TrimSuffix(host, ":80")
	case strings.HasSuffix(host, ":443"):
		host = strings.TrimSuffix(host, ":443")
	}
	return host
}

func isLoopbackHost(hostport string) bool {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return false
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
