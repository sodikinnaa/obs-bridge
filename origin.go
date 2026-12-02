package main

import (
	"net"
	"net/http"
	"strings"
)

// Jenis asal permintaan.
const (
	OriginLocal     = "lokal"     // dari PC ini, langsung (bukan lewat proxy)
	OriginLAN       = "lan"       // langsung dari jaringan lokal (IP privat)
	OriginTailscale = "tailscale" // dari perangkat di akun Tailscale (langsung atau lewat Serve)
	OriginInternet  = "internet"  // dari internet (Funnel) atau asal yang tidak bisa dipastikan
)

// Origin menjelaskan dari mana sebuah permintaan sebenarnya datang.
type Origin struct {
	Kind string `json:"kind"`
	IP   string `json:"ip,omitempty"`
	// Who: nama perangkat Tailscale kalau diketahui.
	Who string `json:"who,omitempty"`
	// User: login Tailscale pemilik perangkat (dari header Tailscale Serve).
	User string `json:"user,omitempty"`
	// Via: "serve" atau "funnel" kalau permintaan diteruskan oleh Tailscale.
	Via string `json:"via,omitempty"`
}

// Header yang ditambahkan proxy. Tailscale Serve/Funnel (ipn/ipnlocal/serve.go)
// menambahkan X-Forwarded-For, X-Forwarded-Host, X-Forwarded-Proto, lalu
// Tailscale-User-Login/Name/Profile-Pic untuk pengguna tailnet atau
// Tailscale-Funnel-Request untuk permintaan dari internet. Proxy lain biasanya
// memakai Forwarded atau X-Real-IP. Satu saja dari header ini cukup untuk
// menganggap permintaan diteruskan proxy, jadi bukan lokal.
var proxyHeaders = []string{
	"Tailscale-User-Login", "Tailscale-User-Name", "Tailscale-User-Profile-Pic",
	"Tailscale-Funnel-Request", "Tailscale-Headers-Info",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port",
	"X-Real-IP", "Forwarded", "Via",
}

var (
	tsIPv4 = mustCIDR("100.64.0.0/10")
	tsIPv6 = mustCIDR("fd7a:115c:a1e0::/48")
)

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func isTailscaleIP(ip net.IP) bool {
	return ip != nil && (tsIPv4.Contains(ip) || tsIPv6.Contains(ip))
}

func hasProxyHeader(r *http.Request) bool {
	for _, h := range proxyHeaders {
		if _, ok := r.Header[http.CanonicalHeaderKey(h)]; ok {
			return true
		}
	}
	return false
}

// forwardedClientIP mengambil IP klien asli dari header proxy. Hanya dipanggil
// kalau koneksi datang dari loopback (proxy di PC ini, yaitu tailscaled).
func forwardedClientIP(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		first := strings.TrimSpace(strings.Split(v, ",")[0])
		if ip := net.ParseIP(strings.Trim(first, "[]")); ip != nil {
			return ip.String()
		}
		if h, _, err := net.SplitHostPort(first); err == nil && net.ParseIP(h) != nil {
			return net.ParseIP(h).String()
		}
	}
	if v := r.Header.Get("Forwarded"); v != "" {
		for _, part := range strings.Split(strings.Split(v, ",")[0], ";") {
			k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && strings.EqualFold(k, "for") {
				val = strings.Trim(val, `"`)
				if h, _, err := net.SplitHostPort(val); err == nil {
					val = h
				}
				if ip := net.ParseIP(strings.Trim(val, "[]")); ip != nil {
					return ip.String()
				}
			}
		}
	}
	return ""
}

// requestOrigin menentukan asal permintaan. Prinsipnya:
//   - Lokal hanya kalau koneksi dari loopback DAN tidak membawa header proxy.
//   - Header proxy hanya dipercaya kalau koneksinya dari loopback (tailscaled
//     di PC ini). Dari alamat lain, header itu diabaikan: siapa saja bisa
//     menulisnya.
//   - Lewat proxy tanpa tanda jelas pengguna tailnet dianggap internet.
func requestOrigin(r *http.Request) Origin {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return Origin{Kind: OriginInternet, IP: host}
	}
	if ip.IsLoopback() {
		if !hasProxyHeader(r) {
			return Origin{Kind: OriginLocal, IP: ip.String()}
		}
		client := forwardedClientIP(r)
		if r.Header.Get("Tailscale-Funnel-Request") != "" {
			return Origin{Kind: OriginInternet, IP: client, Via: "funnel"}
		}
		if login := r.Header.Get("Tailscale-User-Login"); login != "" {
			return Origin{Kind: OriginTailscale, IP: client, User: login, Via: "serve"}
		}
		return Origin{Kind: OriginInternet, IP: client, Via: "proxy"}
	}
	switch {
	case isTailscaleIP(ip):
		return Origin{Kind: OriginTailscale, IP: ip.String()}
	case ip.IsPrivate() || ip.IsLinkLocalUnicast():
		return Origin{Kind: OriginLAN, IP: ip.String()}
	}
	return Origin{Kind: OriginInternet, IP: ip.String()}
}

func isLocalRequest(r *http.Request) bool { return requestOrigin(r).Kind == OriginLocal }

// RateKey adalah kunci batas percobaan: IP asli, atau penanda proxy kalau IP tidak diketahui.
func (o Origin) RateKey() string {
	if o.IP != "" {
		return o.IP
	}
	return o.Kind + "/" + o.Via
}

// String untuk log CLI dan pesan.
func (o Origin) String() string {
	s := o.Kind
	switch o.Kind {
	case OriginTailscale:
		s = "Tailscale"
		if o.Who != "" {
			s += " " + o.Who
		} else if o.User != "" {
			s += " " + o.User
		}
	case OriginInternet:
		s = "internet"
		if o.Via == "funnel" {
			s += " (Funnel)"
		}
	case OriginLAN:
		s = "jaringan lokal"
	}
	if o.IP != "" && o.Kind != OriginLocal {
		s += " " + o.IP
	}
	return s
}
