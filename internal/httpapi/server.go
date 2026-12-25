package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/TomyJans/Donate/internal/admin"
	"github.com/TomyJans/Donate/internal/auth"
	"github.com/TomyJans/Donate/internal/config"
	"github.com/TomyJans/Donate/internal/jobs"
	"github.com/TomyJans/Donate/internal/observability"
	"github.com/TomyJans/Donate/internal/order"
	"github.com/TomyJans/Donate/internal/payment"
	"github.com/TomyJans/Donate/internal/storage"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Version struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Tag     string `json:"tag"`
	BuiltAt string `json:"built_at"`
}
type Server struct {
	Config   config.Config
	Auth     *auth.Service
	Orders   *order.Service
	Payments *payment.Service
	Admin    *admin.Service
	Queue    *jobs.Queue
	Log      *slog.Logger
	Assets   fs.FS
	Version  Version
	Degraded *atomic.Bool
	limits   limiter
}
type requestState struct {
	ID             string
	Session        *auth.Session
	Token, Code    string
	AuthError      error
	Status         int
	SessionRevoked bool
}
type stateKey struct{}

func state(r *http.Request) *requestState { return r.Context().Value(stateKey{}).(*requestState) }

type Envelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Data      any    `json:"data"`
	RequestID string `json:"request_id"`
}

func (s *Server) sessionName() string {
	if s.Config.Development {
		return "donate_session_dev"
	}
	return "__Host-donate_session"
}
func (s *Server) cookieName(part string) string {
	if s.Config.Development {
		return "donate_" + part + "_dev"
	}
	return "__Host-donate_" + part
}
func cookie(r *http.Request, name string) string {
	c, e := r.Cookie(name)
	if e != nil {
		return ""
	}
	return c.Value
}
func (s *Server) setCookie(w http.ResponseWriter, name, value string, expiry time.Time) {
	age := int(time.Until(expiry).Seconds())
	if value == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: !s.Config.Development, HttpOnly: true, SameSite: http.SameSiteLaxMode, Expires: expiry, MaxAge: age})
}
func (s *Server) anonymousCSRF(token string) string {
	h := hmac.New(sha256.New, s.Config.Secret)
	h.Write([]byte("anonymous-csrf:" + token))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}
func (s *Server) respond(w http.ResponseWriter, r *http.Request, status int, code, message string, data any) {
	st := state(r)
	st.Code = code
	st.Status = status
	if code == "OK" && r.Method == "POST" && st.Session != nil && !st.SessionRevoked && !strings.HasSuffix(r.URL.Path, "/logout") {
		session, renewed, e := s.Auth.RenewIfNeeded(r.Context(), st.Token)
		if e != nil {
			s.failure(w, r, e)
			return
		}
		if renewed {
			s.writeSessionCookie(w, r, st.Token, session)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Envelope{code, message, data, st.ID})
}
func (s *Server) ok(w http.ResponseWriter, r *http.Request, v any) { s.respond(w, r, 200, "OK", "", v) }
func (s *Server) failure(w http.ResponseWriter, r *http.Request, e error) {
	s.logAuthBoundary(r, e)
	status, code, message := 200, "INTERNAL_ERROR", "请求未完成"
	switch {
	case errors.Is(e, auth.ErrUnauthorized):
		status, code, message = 401, "UNAUTHORIZED", "请登录"
	case errors.Is(e, auth.ErrBanned):
		status, code, message = 403, "ACCOUNT_BANNED", "账号已封禁"
	case errors.Is(e, auth.ErrConflict):
		code, message = "IDENTITY_CONFLICT", e.Error()
	case errors.Is(e, auth.ErrInvalid), errors.Is(e, order.ErrInvalid):
		code, message = "VALIDATION_FAILED", "请检查输入"
	case errors.Is(e, order.ErrNotFound):
		code, message = "NOT_FOUND", "记录不存在"
	case errors.Is(e, order.ErrForbidden):
		status, code, message = 403, "FORBIDDEN", "无权访问"
	case errors.Is(e, order.ErrConflict):
		code, message = "IDEMPOTENCY_CONFLICT", e.Error()
	case errors.Is(e, order.ErrBusy):
		code, message = "RATE_LIMITED", "请稍后重试"
	case errors.Is(e, order.ErrNotPayable):
		code, message = "ORDER_NOT_PAYABLE", e.Error()
	case errors.Is(e, order.ErrMismatch):
		code, message = "PAYMENT_MISMATCH", "支付核验未通过"
	case errors.Is(e, auth.ErrUpstream):
		code, message = "LOGIN_PROVIDER_UNAVAILABLE", "登录服务暂未响应，请稍后再试或选择其他方式"
	case errors.Is(e, payment.ErrUnavailable), errors.Is(e, payment.ErrProtocol):
		code, message = payment.UserError(e)
	case errors.Is(e, admin.ErrSelfBan):
		code, message = "SELF_BAN_FORBIDDEN", e.Error()
	case errors.Is(e, admin.ErrLastIdentity):
		code, message = "LAST_IDENTITY_FORBIDDEN", e.Error()
	case errors.Is(e, admin.ErrOrderMigrationNotAllowed):
		code, message = "ORDER_MIGRATION_NOT_ALLOWED", "只能迁移尚未关联用户的历史订单"
	default:
		status = 500
		s.Log.ErrorContext(r.Context(), fmt.Sprintf("请求 %s 无法完成，路由 %s", state(r).ID, chi.RouteContext(r.Context()).RoutePattern()), "request_id", state(r).ID, "stage", "http_handler", "reason", observability.ErrorReason(e))
	}
	publicCode, publicMessage, callback := auth.UserError(e)
	if publicCode != "" {
		code, message = publicCode, publicMessage
		// An expired OAuth flow is independent of any existing signed-in
		// account. Do not turn it into a session-invalidating HTTP 401.
		if publicCode != "ACCOUNT_BANNED" {
			status = http.StatusOK
		}
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/user/login" {
		// This endpoint is a browser navigation. Keep the classified server
		// diagnostic while presenting only a fixed, non-sensitive failure code.
		state(r).Code, state(r).Status = code, http.StatusSeeOther
		if callback == "" {
			callback = "authorization"
			if code == "RATE_LIMITED" {
				callback = "rate_limited"
			}
		}
		http.Redirect(w, r, "/auth/complete?error="+callback, http.StatusSeeOther)
		return
	}
	s.respond(w, r, status, code, message, nil)
}
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return auth.ErrInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return auth.ErrInvalid
	}
	return nil
}
func (s *Server) need(w http.ResponseWriter, r *http.Request, adminOnly bool) bool {
	st := state(r)
	if st.AuthError != nil {
		s.failure(w, r, st.AuthError)
		return false
	}
	if st.Session == nil {
		s.failure(w, r, auth.ErrUnauthorized)
		return false
	}
	if adminOnly && !st.Session.Admin {
		s.respond(w, r, 403, "FORBIDDEN", "无权访问", nil)
		return false
	}
	return true
}
func (s *Server) csrfOK(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	trustedOrigin, err := s.Config.PublicOrigin()
	if err != nil || origin != trustedOrigin || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		s.respond(w, r, 403, "CSRF_FAILED", "请求来源无效", nil)
		return false
	}
	st := state(r)
	provided := r.Header.Get("X-CSRF-Token")
	valid := false
	if st.Session != nil {
		valid = s.Auth.CheckCSRF(st.Token, provided)
	} else {
		token := cookie(r, s.cookieName("csrf"))
		valid = len(token) == 43 && hmac.Equal([]byte(s.anonymousCSRF(token)), []byte(provided))
	}
	if !valid {
		s.respond(w, r, 403, "CSRF_FAILED", "请求凭证无效", nil)
	}
	return valid
}
func (s *Server) route(fn http.HandlerFunc, level int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.readScopeOK(w, r) {
			return
		}
		if level > 0 && !s.need(w, r, level == 2) {
			return
		}
		if r.Method == "POST" && !s.csrfOK(w, r) {
			return
		}
		fn(w, r)
	}
}
func (s *Server) Handler() http.Handler {
	mux := chi.NewRouter()
	mux.Use(s.middleware)
	mux.Get("/health/live", func(w http.ResponseWriter, r *http.Request) { s.ok(w, r, map[string]bool{"alive": true}) })
	mux.Get("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if (s.Degraded != nil && s.Degraded.Load()) || s.Auth.Store.DB.PingContext(ctx) != nil {
			s.respond(w, r, 503, "NOT_READY", "服务未就绪", nil)
			return
		}
		s.ok(w, r, map[string]bool{"ready": true})
	})
	mux.Route("/api/v1", func(m chi.Router) {
		m.Get("/site/info", s.route(s.siteInfo, 0))
		m.Get("/user/login", s.route(s.login, 0))
		m.Post("/user/login", s.route(s.login, 0))
		m.Get("/user/oauth/callback/{provider}", s.callback)
		m.Get("/user/login/status", s.route(s.flowStatus, 0))
		m.Post("/user/login/qq/complete", s.route(s.completeQQ, 0))
		m.Get("/user/profile", s.route(s.profile, 1))
		m.Post("/user/session/renew", s.route(func(w http.ResponseWriter, r *http.Request) { s.ok(w, r, nil) }, 1))
		m.Post("/user/logout", s.route(s.logout, 1))
		m.Post("/user/identity/bind", s.route(s.bind, 1))
		m.Get("/order/list", s.route(s.list, 0))
		m.Get("/order/detail", s.route(s.detail, 1))
		m.Post("/order/create", s.route(s.create, 1))
		m.Post("/order/payment/start", s.route(s.startPayment, 1))
		m.Get("/payment/notify", s.notify)
		m.Post("/payment/notify", s.notify)
		m.Get("/payment/return", s.paymentReturn)
		m.Get("/admin/order/list", s.route(s.adminOrders, 2))
		m.Get("/admin/order/detail", s.route(s.detail, 2))
		m.Post("/admin/order/action/preview", s.route(s.preview, 2))
		m.Post("/admin/order/action/execute", s.route(s.execute, 2))
		m.Post("/admin/order/reconcile", s.route(s.reconcile, 2))
		m.Post("/admin/order/migrate", s.route(s.migrateOrder, 2))
		m.Get("/admin/operation/detail", s.route(s.operation, 2))
		m.Post("/admin/order/export", s.route(s.export, 2))
		m.Get("/admin/user/list", s.route(s.users, 2))
		m.Get("/admin/user/detail", s.route(s.user, 2))
		m.Post("/admin/user/ban", s.route(s.ban, 2))
		m.Post("/admin/user/unban", s.route(s.ban, 2))
		m.Post("/admin/user/identity/unbind", s.route(s.unbindIdentity, 2))
		m.Get("/admin/overview", s.route(s.overview, 2))
		m.Get("/admin/audit/list", s.route(s.audit, 2))
		m.Get("/admin/task/list", s.route(s.tasks, 2))
		m.Get("/admin/task/detail", s.route(s.task, 2))
		m.Get("/admin/task/history", s.route(s.taskHistory, 2))
		m.Get("/admin/task/overview", s.route(s.taskOverview, 2))
		m.Post("/admin/task/retry", s.route(s.taskRetry, 2))
	})
	mux.Get("/*", s.static)
	return mux
}
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := chimiddleware.NewWrapResponseWriter(w, r.ProtoMajor)
		w = response
		st := &requestState{ID: storage.NewID().String(), Code: "OK", Status: 200}
		r = r.WithContext(auth.WithRequestID(context.WithValue(r.Context(), stateKey{}, st), st.ID))
		started := time.Now()
		defer func() {
			if v := recover(); v != nil {
				pattern := chi.RouteContext(r.Context()).RoutePattern()
				reason := "panic"
				if err, ok := v.(error); ok {
					reason = observability.ErrorReason(err)
				}
				// Panic strings/errors may contain credentials. The type and stack
				// identify the failing code without serializing the panic value.
				s.Log.ErrorContext(r.Context(), fmt.Sprintf("请求 %s %s %s 发生未处理异常，类型 %T，原因 %s", st.ID, r.Method, pattern, v, reason), "request_id", st.ID, "method", r.Method, "route", pattern, "stage", "http_panic", "panic_type", fmt.Sprintf("%T", v), "reason", reason, "duration_ms", time.Since(started).Milliseconds(), "stack", panicCallsites())
				s.respond(w, r, 500, "INTERNAL_ERROR", "请求未完成", nil)
			}
			// Router and static handlers can write outside respond(). Log the
			// status actually sent, including implicitly successful responses.
			st.Status = response.Status()
			if st.Status == 0 {
				st.Status = http.StatusOK
			}
			if st.Status >= http.StatusBadRequest && st.Code == "OK" {
				st.Code = "HTTP_ERROR"
			}
			uid := ""
			if st.Session != nil {
				uid = st.Session.UserID
			}
			pattern := chi.RouteContext(r.Context()).RoutePattern()
			elapsed := time.Since(started)
			level := completionLogLevel(r.Method, pattern, st.Code, st.Status, elapsed)
			s.Log.Log(r.Context(), level, fmt.Sprintf("请求 %s %s %s 完成，用户 %s，HTTP %d，业务 %s，耗时 %d 毫秒", st.ID, r.Method, pattern, uid, st.Status, st.Code, elapsed.Milliseconds()), "request_id", st.ID, "route", pattern, "user_id", uid, "status", st.Status, "code", st.Code, "duration_ms", elapsed.Milliseconds())
		}()
		w.Header().Set("X-Request-ID", st.ID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Cache-Control", "no-store")
		analyticsSource := ""
		if s.Config.UmamiOrigin != "" {
			analyticsSource = " " + s.Config.UmamiOrigin
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'"+analyticsSource+"; style-src 'self' 'unsafe-inline' https://cdn.amoe.cc; font-src 'self' https://cdn.amoe.cc https://font.sec.miui.com https://cdn-file.hyperos.mi.com https://registry.npmmirror.com/@fontsource/source-code-pro/ data:; img-src 'self' https: data:; connect-src 'self'"+analyticsSource+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self' "+s.Config.EpayURL)
		if !s.Config.Development {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var cookieError error
		r, cookieError = s.resolveSessionCookies(w, r)
		if cookieError != nil {
			s.respond(w, r, http.StatusRequestHeaderFieldsTooLarge, "VALIDATION_FAILED", "会话凭证过多，请清理本站 Cookie", nil)
			return
		}
		if !s.limits.allow(s.clientIP(r)+":http", 600, time.Minute) {
			s.respond(w, r, 429, "RATE_LIMITED", "请稍后重试", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Only code locations are logged: runtime/debug.Stack also serializes argument
// slots, which may contain credentials even when the panic value is omitted.
func panicCallsites() string {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var stack strings.Builder
	for {
		frame, more := frames.Next()
		fmt.Fprintf(&stack, "%s\n\t%s:%d\n", frame.Function, frame.File, frame.Line)
		if !more {
			break
		}
	}
	return stack.String()
}

func (s *Server) clientIP(r *http.Request) string {
	if s.Config.RealIPHeader != "" {
		values := r.Header.Values(s.Config.RealIPHeader)
		if len(values) == 1 {
			chain := strings.SplitN(values[0], ",", 33)
			if len(chain) <= 32 {
				var first netip.Addr
				for _, value := range chain {
					forwarded, err := netip.ParseAddr(strings.TrimSpace(value))
					if err != nil || forwarded.Zone() != "" {
						first = netip.Addr{}
						break
					}
					if !first.IsValid() {
						first = forwarded.Unmap()
					}
				}
				if first.IsValid() {
					return first.String()
				}
			}
		}
	}
	a, e := netip.ParseAddrPort(r.RemoteAddr)
	var ip netip.Addr
	if e == nil {
		ip = a.Addr().Unmap()
	} else {
		ip, _ = netip.ParseAddr(r.RemoteAddr)
		ip = ip.Unmap()
	}
	if !ip.IsValid() {
		return "0.0.0.0"
	}
	return ip.String()
}

type limitEntry struct {
	count int
	until time.Time
}
type limiter struct {
	mu      sync.Mutex
	entries map[string]limitEntry
}

func (l *limiter) allow(key string, n int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[string]limitEntry{}
	}
	now := time.Now()
	v := l.entries[key]
	if now.After(v.until) {
		if len(l.entries) >= 8192 {
			for k, e := range l.entries {
				if now.After(e.until) {
					delete(l.entries, k)
				}
			}
			if len(l.entries) >= 8192 {
				return false
			}
		}
		v = limitEntry{until: now.Add(window)}
	}
	if v.count >= n {
		return false
	}
	v.count++
	l.entries[key] = v
	return true
}
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	routePath := p
	if p == "" || p == "." || p == "admin" || p == "auth/complete" || p == "terms" || p == "privacy" {
		p = "index.html"
	} else if p != "robots.txt" && p != "sitemap.xml" && p != "llms.txt" && !strings.HasPrefix(p, "assets/") {
		state(r).Status = 404
		http.NotFound(w, r)
		return
	}
	if s.Assets == nil {
		http.Error(w, "请先构建前端", 503)
		return
	}
	b, e := fs.ReadFile(s.Assets, p)
	if e != nil {
		state(r).Status = 404
		http.NotFound(w, r)
		return
	}
	if p == "index.html" {
		canonicalPath := "/"
		switch routePath {
		case "terms":
			canonicalPath = "/" + routePath
			b = bytes.Replace(b, []byte("<title>捐赠 TomyJan</title>"), []byte("<title>用户协议 · 捐赠 TomyJan</title>"), 1)
			b = bytes.Replace(b, []byte(`name="description" content="支持 TomyJan 的开源项目，查看捐赠记录与项目动态。"`), []byte(`name="description" content="了解 Donate 网站、账号、捐赠与支付服务的使用条款。"`), 1)
		case "privacy":
			canonicalPath = "/" + routePath
			b = bytes.Replace(b, []byte("<title>捐赠 TomyJan</title>"), []byte("<title>隐私政策 · 捐赠 TomyJan</title>"), 1)
			b = bytes.Replace(b, []byte(`name="description" content="支持 TomyJan 的开源项目，查看捐赠记录与项目动态。"`), []byte(`name="description" content="了解 Donate 网站及其登录、支付服务如何处理相关信息。"`), 1)
		case "admin", "auth/complete":
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			canonicalPath = ""
		}
		const canonicalMarker = `<link rel="canonical" href="https://donate.tomys.top/">`
		if canonicalPath != "/" {
			replacement := []byte("")
			if canonicalPath != "" {
				replacement = []byte(`<link rel="canonical" href="https://donate.tomys.top` + canonicalPath + `">`)
			}
			b = bytes.Replace(b, []byte(canonicalMarker), replacement, 1)
		}
	}
	if strings.HasSuffix(p, ".js") {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	} else if strings.HasSuffix(p, ".css") {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else if strings.HasSuffix(p, ".html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	} else if p == "robots.txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else if p == "sitemap.xml" {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	} else if p == "llms.txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if strings.HasPrefix(p, "assets/") {
		if len(w.Header().Values("Set-Cookie")) > 0 {
			w.Header().Set("Cache-Control", "private,no-store")
		} else {
			w.Header().Set("Cache-Control", "public,max-age=31536000,immutable")
		}
	}
	_, _ = w.Write(b)
}
func filter(r *http.Request) (admin.Filter, error) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("page_size"))
	if size == 0 {
		size = 20
	}
	f := admin.Filter{UserID: q.Get("user_id"), Search: q.Get("search"), Status: q.Get("status"), Channel: q.Get("channel"), Visibility: q.Get("visibility"), From: q.Get("from"), To: q.Get("to"), Sort: q.Get("sort"), Direction: q.Get("direction"), Page: page, Size: size, Action: q.Get("action")}
	for _, p := range []struct {
		key  string
		dest **int64
	}{{"minimum", &f.Min}, {"maximum", &f.Max}} {
		if q.Get(p.key) != "" {
			v, e := strconv.ParseInt(q.Get(p.key), 10, 64)
			if e != nil || v < 0 {
				return f, auth.ErrInvalid
			}
			*p.dest = &v
		}
	}
	return f, nil
}
