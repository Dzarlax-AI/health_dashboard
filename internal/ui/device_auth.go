package ui

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"health-receiver/internal/accessauth"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/registry"
	"health-receiver/internal/tenants"
)

func (h *Handler) authMethods(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	methods := []string{"manual"}
	if h.accessVerifier != nil {
		methods = []string{"browser", "manual"}
	}
	jsonResponse(w, clientapi.AuthMethodsResponse{Methods: methods})
}

var devicePage = template.Must(template.New("device").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Text.Title}} · Health</title>
<style>` + authPageStyle + `
dl{overflow-wrap:anywhere}dt{margin-top:16px;color:#6b6560;font-size:14px}dd{margin-top:4px}
p{margin-top:18px;line-height:1.45;font-size:14px}button{min-height:44px}</style></head>
<body><main class="box"><h1>{{.Text.Title}}</h1>
<dl><dt>{{.Text.Profile}}</dt><dd><bdi>{{.Username}}</bdi></dd>
<dt>{{.Text.Device}}</dt><dd><bdi>{{.Name}}</bdi></dd>
<dt>{{.Text.Access}}</dt><dd>{{if eq .Scope "read"}}{{.Text.Read}}{{else}}{{.Text.Full}}{{end}}</dd></dl>
<p>{{.Text.Warning}}</p>
<form method="post" action="/auth/device">
<input type="hidden" name="username" value="{{.Username}}">
<input type="hidden" name="name" value="{{.Name}}">
<input type="hidden" name="scope" value="{{.Scope}}">
<input type="hidden" name="challenge" value="{{.Challenge}}">
<input type="hidden" name="state" value="{{.State}}">
<button type="submit" name="confirm" value="yes">{{.Text.Confirm}}</button>
</form></main></body></html>`))

type deviceCopy struct{ Title, Profile, Device, Access, Read, Full, Warning, Confirm string }

var deviceTexts = map[string]deviceCopy{
	"en": {"Connect a device?", "Profile", "Device", "Access", "View only", "View and update data", "Only connect if you started sign-in in Health Sync on this device. Otherwise, close this window.", "Connect device"},
	"ru": {"Подключить устройство?", "Профиль", "Устройство", "Доступ", "Только просмотр", "Просмотр и изменение данных", "Подтверди вход, только если ты сейчас входишь в Health Sync на этом устройстве. Иначе закрой окно.", "Подключить устройство"},
	"sr": {"Povezati uređaj?", "Profil", "Uređaj", "Pristup", "Samo pregled", "Pregled i izmena podataka", "Potvrdi samo ako se upravo prijavljuješ u Health Sync na ovom uređaju. U suprotnom zatvori prozor.", "Poveži uređaj"},
}

func (h *Handler) deviceAuth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "same-origin")
	if h.accessVerifier == nil {
		http.NotFound(w, r)
		return
	}
	if len(r.Header.Values("X-API-Key")) != 0 {
		writeAPIAuthenticationRequired(w)
		return
	}
	identity, err := h.cloudflareIdentity(r)
	if errors.Is(err, accessauth.ErrUnavailable) {
		http.Error(w, "authentication temporarily unavailable", 503)
		return
	}
	if err != nil || identity == nil {
		writeAPIAuthenticationRequired(w)
		return
	}
	if r.Method == http.MethodPost && !h.sameOrigin(r) {
		http.Error(w, "same-origin request required", 403)
		return
	}
	if _, _, _, ok := h.resolveAccessUsername(r.Context(), identity.Username); !ok {
		writeAPIAuthenticationRequired(w)
		return
	}
	v := r.URL.Query()
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.ParseForm() != nil || r.PostForm.Get("username") != identity.Username || r.PostForm.Get("confirm") != "yes" {
			http.Error(w, "invalid confirmation", 400)
			return
		}
		v = r.PostForm
	}
	name, scope := strings.TrimSpace(v.Get("name")), v.Get("scope")
	state, challenge := v.Get("state"), v.Get("challenge")
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		(scope != "read" && scope != "full") || state == "" || len(state) > 512 || strings.IndexFunc(state, unicode.IsControl) >= 0 ||
		!registry.ValidDeviceChallenge(challenge) || (v.Has("code_challenge_method") && v.Get("code_challenge_method") != "S256") {
		http.Error(w, "invalid device request", 400)
		return
	}
	if r.Method == http.MethodPost {
		code, err := h.reg.CreateDeviceCode(r.Context(), identity.Username, challenge, name, scope)
		if err != nil {
			http.Error(w, "device confirmation failed", 500)
			return
		}
		query := url.Values{"code": {code}, "state": {state}}
		w.Header().Set("Location", "com.dzarlax.health-sync://auth?"+query.Encode())
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	lang := v.Get("lang")
	if lang == "" {
		lang, _, _ = strings.Cut(r.Header.Get("Accept-Language"), ",")
		lang, _, _ = strings.Cut(lang, "-")
		lang, _, _ = strings.Cut(lang, ";")
		lang = strings.ToLower(lang)
	}
	lang = supportedLang(strings.TrimSpace(lang))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = devicePage.Execute(w, struct {
		Lang, Username, Name, Scope, State, Challenge string
		Text                                          deviceCopy
	}{lang, identity.Username, name, scope, state, challenge, deviceTexts[lang]})
}

func (h *Handler) deviceToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input clientapi.DeviceTokenRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if h.accessVerifier != nil && h.reg != nil && dec.Decode(&input) == nil && dec.Decode(new(any)) == io.EOF {
		key, d, err := h.reg.ExchangeDeviceCode(r.Context(), input.Code, input.Verifier)
		if err == nil {
			jsonResponse(w, clientapi.DeviceTokenResponse{APIKey: key, Username: d.Username, Scope: d.Scope, DeviceID: d.ID.String()})
			return
		}
	}
	jsonError(w, "invalid device exchange", http.StatusBadRequest)
}

func (h *Handler) devices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.reg == nil || h.mgr.LegacyMode() {
		http.NotFound(w, r)
		return
	}
	u, err := h.reg.GetBySchema(r.Context(), h.tenantSchema(r))
	if err != nil {
		writeAPIAuthenticationRequired(w)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		devices, err := h.reg.Devices(r.Context(), u.Username)
		if err != nil {
			http.Error(w, "device list unavailable", 500)
			return
		}
		jsonResponse(w, clientapi.DevicesResponse{Devices: devices})
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		jsonError(w, "invalid device id", 400)
		return
	}
	h.revokeDevice(w, r, u.Username, id)
}

func (h *Handler) revokeCurrentDevice(w http.ResponseWriter, r *http.Request) {
	d, ok := tenants.RequestDevice(r)
	if !ok {
		http.Error(w, "device key required", 403)
		return
	}
	h.revokeDevice(w, r, d.Username, d.ID)
}

func (h *Handler) revokeDevice(w http.ResponseWriter, r *http.Request, username string, id uuid.UUID) {
	if err := h.reg.RevokeDevice(r.Context(), username, id); err != nil {
		http.Error(w, "device revocation failed", 500)
		return
	}
	// Access is gone. A phone cannot retry with a revoked key, so a failure here is
	// left to tenants.StopRevokedPushes, which repeats this every minute.
	if db := h.tenantDB(r); db != nil {
		if err := db.DisablePushDevices(r.Context(), id); err != nil {
			log.Printf("[DEVICES] stop pushes of a revoked device: %v", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
