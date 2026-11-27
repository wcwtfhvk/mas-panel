// Package config holds the startup-level options. Runtime settings that can be
// changed from the web panel live in internal/store instead.
package config

import (
	"os"
	"strconv"
)

// Options are resolved once at boot: flags > environment > built-in defaults.
type Options struct {
	DataDir    string
	ListenAddr string
	Port       int // plain-HTTP management port, always on
	HTTPPort   int // ACME HTTP-01 challenge / redirect, 0 disables
	TLSPort    int // HTTPS port
	TLSEnabled bool

	Domain    string
	AdminUser string
	AdminPass string

	CertMode  string // auto | manual | selfsigned | off
	ACMEEmail string
	LogLevel  string
	TimeZone  string
}

func Defaults() Options {
	return Options{
		DataDir:    "/usr/local/mas-panel/data",
		ListenAddr: "0.0.0.0",
		Port:       8081,
		HTTPPort:   80,
		TLSPort:    443,
		TLSEnabled: true,
		Domain:     "",
		AdminUser:  "sysadmin",
		AdminPass:  "",
		CertMode:   "auto",
		ACMEEmail:  "",
		LogLevel:   "info",
		TimeZone:   "Asia/Shanghai",
	}
}

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

// FromEnv overlays MAS_PANEL_* variables on top of o (used by install.sh and Docker).
func FromEnv(o Options) Options {
	o.DataDir = envStr("MAS_PANEL_DATA", o.DataDir)
	o.ListenAddr = envStr("MAS_PANEL_LISTEN", o.ListenAddr)
	o.Port = envInt("MAS_PANEL_PORT", o.Port)
	o.HTTPPort = envInt("MAS_PANEL_HTTP_PORT", o.HTTPPort)
	o.TLSPort = envInt("MAS_PANEL_TLS_PORT", o.TLSPort)
	o.TLSEnabled = envBool("MAS_PANEL_TLS_ENABLED", o.TLSEnabled)
	o.Domain = envStr("MAS_PANEL_DOMAIN", o.Domain)
	o.AdminUser = envStr("MAS_PANEL_ADMIN_USER", o.AdminUser)
	o.AdminPass = envStr("MAS_PANEL_ADMIN_PASS", o.AdminPass)
	o.CertMode = envStr("MAS_PANEL_CERT_MODE", o.CertMode)
	o.ACMEEmail = envStr("MAS_PANEL_ACME_EMAIL", o.ACMEEmail)
	o.LogLevel = envStr("MAS_PANEL_LOG_LEVEL", o.LogLevel)
	o.TimeZone = envStr("MAS_PANEL_TZ", o.TimeZone)
	return o
}

// ValidCertMode reports whether s is one of the four supported TLS modes.
func ValidCertMode(s string) bool {
	switch s {
	case "auto", "manual", "selfsigned", "off":
		return true
	}
	return false
}
