// Package cert owns TLS material: ACME (autocert) auto-issue/renewal, manual
// certificates, self-signed fallback, expiry inspection and expiry alerts.
package cert

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"mas-panel/internal/store"
)

type CertInfo struct {
	File         string   `json:"file"`
	CommonName   string   `json:"common_name"`
	DNSNames     []string `json:"dns_names"`
	Issuer       string   `json:"issuer"`
	SerialNumber string   `json:"serial_number"`
	Fingerprint  string   `json:"fingerprint"`
	NotBefore    string   `json:"not_before"`
	NotAfter     string   `json:"not_after"`
	DaysLeft     int      `json:"days_left"`
	SelfSigned   bool     `json:"self_signed"`
}

type Status struct {
	Mode            string     `json:"mode"`
	ACMEEmail       string     `json:"acme_email"`
	ACMEDirectory   string     `json:"acme_directory"`
	AlertDays       int        `json:"alert_days"`
	RenewBeforeDays int        `json:"renew_before_days"`
	Source          string     `json:"source"`
	Primary         *CertInfo  `json:"primary"`
	Certs           []CertInfo `json:"certs"`
	DaysLeft        int        `json:"days_left"`
	Alert           bool       `json:"alert"`
	Message         string     `json:"message"`
	CacheDir        string     `json:"cache_dir"`
}

type Manager struct {
	mu     sync.RWMutex
	st     *store.Store
	dir    string
	mode   string
	acme   *autocert.Manager
	manual *tls.Certificate
	self   *tls.Certificate
}

func New(st *store.Store) *Manager {
	return &Manager{st: st, dir: filepath.Join(st.Dir(), "certs")}
}

func (m *Manager) CacheDir() string { return filepath.Join(m.dir, "acme") }

func (m *Manager) ManualPaths() (string, string) {
	return filepath.Join(m.dir, "manual.crt"), filepath.Join(m.dir, "manual.key")
}

func (m *Manager) SelfPaths() (string, string) {
	return filepath.Join(m.dir, "selfsigned.crt"), filepath.Join(m.dir, "selfsigned.key")
}

// Rebuild is called at boot and whenever the panel changes certificate settings.
// Replacing the autocert.Manager also drops its in-memory certificate cache,
// which is what makes a forced renewal take effect immediately.
func (m *Manager) Rebuild() error {
	_ = os.MkdirAll(m.CacheDir(), 0o700)
	st := m.st.Get()
	mode := st.Cert.Mode
	if mode == "" {
		mode = "auto"
	}

	var acmeMgr *autocert.Manager
	if mode == "auto" {
		dirURL := st.Cert.ACMEDirectory
		if dirURL == "" {
			dirURL = store.LEProduction
		}
		renewBefore := time.Duration(st.Cert.RenewBeforeDay) * 24 * time.Hour
		if renewBefore <= 0 {
			renewBefore = 30 * 24 * time.Hour
		}
		acmeMgr = &autocert.Manager{
			Prompt:      autocert.AcceptTOS,
			Email:       st.Cert.ACMEEmail,
			Cache:       autocert.DirCache(m.CacheDir()),
			RenewBefore: renewBefore,
			Client:      &acme.Client{DirectoryURL: dirURL},
			HostPolicy: func(ctx context.Context, host string) error {
				s := m.st.Get()
				for _, d := range s.Domains {
					if d.Enabled && strings.EqualFold(strings.TrimSpace(d.Name), host) {
						return nil
					}
				}
				if !s.Server.StrictHost {
					return nil
				}
				return fmt.Errorf("host %q is not in the enabled domain list", host)
			},
		}
	}

	var manual *tls.Certificate
	if mode == "manual" {
		crt, key := m.ManualPaths()
		if _, err := os.Stat(crt); err == nil {
			c, err := tls.LoadX509KeyPair(crt, key)
			if err == nil {
				manual = &c
			}
		}
	}

	var self *tls.Certificate
	if mode == "selfsigned" {
		c, err := m.loadOrCreateSelfSigned()
		if err != nil {
			return err
		}
		self = &c
	}

	m.mu.Lock()
	m.mode, m.acme, m.manual, m.self = mode, acmeMgr, manual, self
	m.mu.Unlock()
	return nil
}

func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.RLock()
	mode, a, manual, self := m.mode, m.acme, m.manual, m.self
	m.mu.RUnlock()
	switch mode {
	case "auto":
		if a == nil {
			return nil, errors.New("ACME manager is not initialized")
		}
		return a.GetCertificate(hello)
	case "manual":
		if manual == nil {
			return nil, errors.New("manual certificate not uploaded")
		}
		return manual, nil
	case "selfsigned":
		if self == nil {
			return nil, errors.New("self-signed certificate not generated")
		}
		return self, nil
	}
	return nil, errors.New("TLS is disabled")
}

func (m *Manager) HTTPHandler(fallback http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.RLock()
		a := m.acme
		m.mu.RUnlock()
		if a == nil {
			fallback.ServeHTTP(w, r)
			return
		}
		a.HTTPHandler(fallback).ServeHTTP(w, r)
	})
}

func (m *Manager) Mode() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mode
}

// ---------- self-signed ----------

func (m *Manager) loadOrCreateSelfSigned() (tls.Certificate, error) {
	crt, key := m.SelfPaths()
	if _, e1 := os.Stat(crt); e1 == nil {
		if _, e2 := os.Stat(key); e2 == nil {
			return tls.LoadX509KeyPair(crt, key)
		}
	}
	domains := []string{}
	for _, d := range m.st.Get().Domains {
		if d.Name != "" && d.Name != "localhost" {
			domains = append(domains, d.Name)
		}
	}
	if len(domains) == 0 {
		domains = []string{"localhost"}
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: domains[0], Organization: []string{"MAS Panel"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              domains,
		IsCA:                  false,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	if err := os.WriteFile(crt, certPEM, 0o644); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(key, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPEM, keyPEM)
}

// ---------- manual upload ----------

func (m *Manager) SaveManual(certPEM, keyPEM string) error {
	certPEM = strings.TrimSpace(certPEM) + "\n"
	keyPEM = strings.TrimSpace(keyPEM) + "\n"
	if _, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM)); err != nil {
		return fmt.Errorf("certificate/key pair is invalid: %w", err)
	}
	crt, key := m.ManualPaths()
	if err := os.WriteFile(crt+".tmp", []byte(certPEM), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(key+".tmp", []byte(keyPEM), 0o600); err != nil {
		return err
	}
	if err := os.Rename(crt+".tmp", crt); err != nil {
		return err
	}
	if err := os.Rename(key+".tmp", key); err != nil {
		return err
	}
	return m.Rebuild()
}

// ---------- inspection ----------

func parseCertFile(path, label string) ([]CertInfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []CertInfo
	rest := b
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(c.Raw)
		out = append(out, CertInfo{
			File:         label,
			CommonName:   c.Subject.CommonName,
			DNSNames:     c.DNSNames,
			Issuer:       c.Issuer.CommonName,
			SerialNumber: c.SerialNumber.String(),
			Fingerprint:  hex.EncodeToString(sum[:]),
			NotBefore:    c.NotBefore.Format(time.RFC3339),
			NotAfter:     c.NotAfter.Format(time.RFC3339),
			DaysLeft:     int(time.Until(c.NotAfter).Hours() / 24),
			SelfSigned:   c.Issuer.CommonName == c.Subject.CommonName,
		})
	}
	return out, nil
}

func (m *Manager) collect() ([]CertInfo, string) {
	var all []CertInfo
	source := m.Mode()
	switch source {
	case "auto":
		entries, err := os.ReadDir(m.CacheDir())
		if err == nil {
			for _, e := range entries {
				n := e.Name()
				if e.IsDir() || strings.HasSuffix(n, ".key") || strings.Contains(n, "+") || strings.HasSuffix(n, ".tmp") {
					continue
				}
				ci, err := parseCertFile(filepath.Join(m.CacheDir(), n), n)
				if err == nil {
					all = append(all, ci...)
				}
			}
		}
		source = "acme"
	case "manual":
		crt, _ := m.ManualPaths()
		if ci, err := parseCertFile(crt, "manual.crt"); err == nil {
			all = append(all, ci...)
		}
		source = "manual"
	case "selfsigned":
		crt, _ := m.SelfPaths()
		if ci, err := parseCertFile(crt, "selfsigned.crt"); err == nil {
			all = append(all, ci...)
		}
		source = "selfsigned"
	default:
		source = "off"
	}
	// Leaf certificates only; drop intermediate/CA entries from the list.
	leaves := make([]CertInfo, 0, len(all))
	for _, c := range all {
		if c.CommonName != "" || len(c.DNSNames) > 0 {
			leaves = append(leaves, c)
		}
	}
	sort.Slice(leaves, func(i, j int) bool { return leaves[i].NotAfter < leaves[j].NotAfter })
	return leaves, source
}

func (m *Manager) Status() Status {
	st := m.st.Get()
	all, source := m.collect()
	s := Status{
		Mode: st.Cert.Mode, ACMEEmail: st.Cert.ACMEEmail,
		ACMEDirectory: st.Cert.ACMEDirectory, AlertDays: st.Cert.AlertDays,
		RenewBeforeDays: st.Cert.RenewBeforeDay,
		Source:          source, Certs: all, CacheDir: m.CacheDir(), DaysLeft: -1,
	}
	primary := m.st.PrimaryDomain()
	for i := range all {
		match := strings.EqualFold(all[i].CommonName, primary)
		if !match {
			for _, d := range all[i].DNSNames {
				if strings.EqualFold(d, primary) {
					match = true
					break
				}
			}
		}
		if match || s.Primary == nil {
			c := all[i]
			s.Primary = &c
			if match {
				break
			}
		}
	}
	if s.Primary != nil {
		s.DaysLeft = s.Primary.DaysLeft
		s.Alert = s.DaysLeft <= st.Cert.AlertDays
	}
	switch {
	case st.Cert.Mode == "off":
		s.Message = "TLS disabled; panel is served over plain HTTP only."
	case len(all) == 0 && st.Cert.Mode == "auto":
		s.Message = "No certificate issued yet. It will be requested on the first HTTPS request to an enabled domain."
	case len(all) == 0 && st.Cert.Mode == "manual":
		s.Message = "No manual certificate uploaded."
	case s.Alert:
		s.Message = fmt.Sprintf("Certificate expires in %d day(s); renewal is required.", s.DaysLeft)
	default:
		s.Message = "Certificate is valid."
	}
	return s
}

// Renew drops the ACME cache and rebuilds the manager. autocert then issues a
// fresh certificate on the next TLS handshake. For manual mode the caller must
// upload a new pair; self-signed mode regenerates the pair.
func (m *Manager) Renew() (string, error) {
	st := m.st.Get()
	switch st.Cert.Mode {
	case "auto":
		entries, err := os.ReadDir(m.CacheDir())
		if err != nil {
			return "", err
		}
		n := 0
		for _, e := range entries {
			if !e.IsDir() {
				if os.Remove(filepath.Join(m.CacheDir(), e.Name())) == nil {
					n++
				}
			}
		}
		if err := m.Rebuild(); err != nil {
			return "", err
		}
		return fmt.Sprintf("Removed %d cached ACME file(s); a new certificate will be issued on the next HTTPS request.", n), nil
	case "selfsigned":
		crt, key := m.SelfPaths()
		_ = os.Remove(crt)
		_ = os.Remove(key)
		if err := m.Rebuild(); err != nil {
			return "", err
		}
		return "Self-signed certificate regenerated (valid 365 days).", nil
	case "manual":
		return "Manual mode: upload the renewed certificate and key from the panel.", nil
	default:
		return "TLS is disabled; nothing to renew.", nil
	}
}

// CheckAndAlert is driven by cron. It logs an audit entry and POSTs a webhook
// when any certificate is inside the alert window or already expired.
func (m *Manager) CheckAndAlert() {
	st := m.st.Get()
	if st.Cert.Mode == "off" {
		return
	}
	s := m.Status()
	var expiring []CertInfo
	for _, c := range s.Certs {
		if c.DaysLeft <= st.Cert.AlertDays {
			expiring = append(expiring, c)
		}
	}
	if len(expiring) == 0 {
		return
	}
	names := make([]string, 0, len(expiring))
	for _, c := range expiring {
		names = append(names, fmt.Sprintf("%s(%dd)", c.CommonName, c.DaysLeft))
	}
	msg := fmt.Sprintf("certificate expiry warning: %s", strings.Join(names, ", "))
	m.st.AppendLog("audit", map[string]any{
		"ts": time.Now().Unix(), "event": "cert_expiring", "level": "warn",
		"actor": "system", "detail": msg,
	})
	if st.Cert.AlertWebhook == "" {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"event": "cert_expiring", "message": msg,
		"site": st.Server.SiteName, "certs": expiring,
		"ts": time.Now().Format(time.RFC3339),
	})
	req, err := http.NewRequest(http.MethodPost, st.Cert.AlertWebhook, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		m.st.AppendLog("audit", map[string]any{
			"ts": time.Now().Unix(), "event": "alert_webhook_failed", "level": "error",
			"actor": "system", "detail": err.Error(),
		})
		return
	}
	_ = resp.Body.Close()
}

func (m *Manager) TestWebhook() error {
	st := m.st.Get()
	if st.Cert.AlertWebhook == "" {
		return errors.New("alert webhook URL is empty")
	}
	payload, _ := json.Marshal(map[string]any{
		"event": "test", "message": "MAS Panel certificate alert test",
		"site": st.Server.SiteName, "ts": time.Now().Format(time.RFC3339),
	})
	req, err := http.NewRequest(http.MethodPost, st.Cert.AlertWebhook, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
