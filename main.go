// mas-panel - self-hosted distributor + management panel for PowerShell one-liner scripts.
package main

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"mas-panel/internal/api"
	"mas-panel/internal/auth"
	"mas-panel/internal/cert"
	"mas-panel/internal/config"
	"mas-panel/internal/script"
	"mas-panel/internal/store"
	"mas-panel/internal/web"
)

var version = "1.0.0"

func main() {
	// The renderer is injected here so script does not depend on the web package.
	script.DefaultTemplate = web.BootstrapPS1

	o := config.FromEnv(config.Defaults())
	root := &cobra.Command{
		Use:   "mas-panel",
		Short: "Self-hosted script distributor with a web management panel",
	}

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the distributor, HTTPS listener and management API",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !config.ValidCertMode(o.CertMode) && o.CertMode != "" {
				return fmt.Errorf("invalid cert mode %q (auto|manual|selfsigned|off)", o.CertMode)
			}
			return runServe(o)
		},
	}
	f := serve.Flags()
	f.StringVarP(&o.DataDir, "data", "d", o.DataDir, "data directory (state.json, scripts, certs, logs)")
	f.StringVarP(&o.ListenAddr, "listen", "l", o.ListenAddr, "listen address")
	f.IntVarP(&o.Port, "port", "p", o.Port, "plain HTTP management port")
	f.IntVar(&o.HTTPPort, "http-port", o.HTTPPort, "ACME HTTP-01 / redirect port (0 disables)")
	f.IntVar(&o.TLSPort, "tls-port", o.TLSPort, "HTTPS port")
	f.BoolVar(&o.TLSEnabled, "tls", o.TLSEnabled, "enable the HTTPS listener")
	f.StringVar(&o.Domain, "domain", o.Domain, "initial primary domain")
	f.StringVar(&o.AdminUser, "admin-user", o.AdminUser, "initial admin username")
	f.StringVar(&o.AdminPass, "admin-pass", o.AdminPass, "initial admin password (random if empty)")
	f.StringVar(&o.CertMode, "cert-mode", o.CertMode, "auto|manual|selfsigned|off")
	f.StringVar(&o.ACMEEmail, "acme-email", o.ACMEEmail, "ACME account email")
	f.StringVar(&o.LogLevel, "log-level", o.LogLevel, "debug|info|warn|error")
	f.StringVar(&o.TimeZone, "tz", o.TimeZone, "time zone")

	reset := &cobra.Command{
		Use:   "reset",
		Short: "Reset the first admin's password (like `h-ui reset`)",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := store.Open(o.DataDir)
			if err != nil {
				return err
			}
			pwd, _ := cmd.Flags().GetString("pass")
			if pwd == "" {
				pwd = store.RandomSecret(6)
			}
			h, err := store.HashPassword(pwd)
			if err != nil {
				return err
			}
			name := ""
			if err := st.Update(func(s *store.State) error {
				for i := range s.Users {
					if s.Users[i].Role == "admin" {
						s.Users[i].PasswordHash = h
						s.Users[i].FailedCount = 0
						s.Users[i].LockedUntil = 0
						s.Users[i].Enabled = true
						name = s.Users[i].Username
						return nil
					}
				}
				return fmt.Errorf("no admin account found; run `serve` once first")
			}); err != nil {
				return err
			}
			fmt.Printf("username: %s\npassword: %s\n", name, pwd)
			return nil
		},
	}
	reset.Flags().StringVarP(&o.DataDir, "data", "d", o.DataDir, "data directory")
	reset.Flags().String("pass", "", "new password (random 12 chars if empty)")

	hashCmd := &cobra.Command{
		Use:   "hash <file>",
		Short: "Print the uppercase SHA256 of a file (for pinning a script)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			s := sha256.Sum256(b)
			fmt.Printf("%s  %d bytes  %s\n", strings.ToUpper(hex.EncodeToString(s[:])), len(b), args[0])
			return nil
		},
	}

	ver := &cobra.Command{
		Use:   "version",
		Short: "Print version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("mas-panel version %s\n", version)
		},
	}

	root.AddCommand(serve, reset, hashCmd, ver)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// applyInstallOverrides consumes the optional MAS_PANEL_* variables written by
// install.sh for settings that are otherwise only reachable through the panel.
func applyInstallOverrides(st *store.Store) {
	_ = st.Update(func(s *store.State) error {
		if v := os.Getenv("MAS_PANEL_UPSTREAMS"); v != "" {
			parts := strings.FieldsFunc(v, func(r rune) bool { return r == '|' || r == '\n' || r == ',' })
			clean := make([]string, 0, len(parts))
			for _, p := range parts {
				if p = strings.TrimSpace(p); p != "" {
					clean = append(clean, p)
				}
			}
			if len(clean) > 0 && len(s.Scripts) > 0 {
				s.Scripts[0].UpstreamURLs = clean
				// A custom source cannot use the upstream project's pinned hash.
				s.Scripts[0].ExpectedHash = ""
			}
		}
		if v := os.Getenv("MAS_PANEL_STRICT_HOST"); v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				s.Server.StrictHost = b
			}
		}
		if v := os.Getenv("MAS_PANEL_PUBLIC_PAGE"); v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				s.Server.ShowPublicPage = b
			}
		}
		if v := os.Getenv("MAS_PANEL_SITE_NAME"); v != "" {
			s.Server.SiteName = v
		}
		return nil
	})
}

func runServe(o config.Options) error {
	if loc, err := time.LoadLocation(o.TimeZone); err == nil {
		time.Local = loc
	}
	st, err := store.Open(o.DataDir)
	if err != nil {
		return err
	}
	wasInitialized := st.Get().Initialized
	generated, err := st.Bootstrap(o.Domain, o.AdminUser, o.AdminPass, o.CertMode, o.ACMEEmail, o.TimeZone, o.LogLevel)
	if err != nil {
		return err
	}
	// Installer-supplied overrides apply only on the very first boot, so later
	// edits made from the panel are never overwritten by a restart.
	if !wasInitialized {
		applyInstallOverrides(st)
	}
	if generated != "" {
		log.Printf("==================================================")
		log.Printf("  initial admin : %s", o.AdminUser)
		log.Printf("  initial pass  : %s", generated)
		log.Printf("  (change it in the panel or use `mas-panel reset`)")
		log.Printf("==================================================")
	}

	cm := cert.New(st)
	if err := cm.Rebuild(); err != nil {
		return err
	}
	a := &auth.Auth{Store: st, Limiter: auth.NewIPLimiter(30, 10*time.Minute)}
	panel := api.New(st, a, cm, o, version)
	panel.StartCron()
	h := panel.Handler()

	mode := st.Get().Cert.Mode
	tlsOn := o.TLSEnabled && mode != "off"

	mainLn, err := net.Listen("tcp", fmt.Sprintf("%s:%d", o.ListenAddr, o.Port))
	if err != nil {
		return fmt.Errorf("cannot listen on management port: %w", err)
	}
	mainSrv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		if err := mainSrv.Serve(mainLn); err != nil && err != http.ErrServerClosed {
			log.Printf("management listener stopped: %v", err)
		}
	}()

	if tlsOn {
		tlsLn, err := net.Listen("tcp", fmt.Sprintf("%s:%d", o.ListenAddr, o.TLSPort))
		if err != nil {
			log.Printf("WARN: HTTPS port %d unavailable: %v", o.TLSPort, err)
		} else {
			tlsSrv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
			go func() {
				log.Printf("HTTPS listener on %s (GetCertificate=%s)", tlsLn.Addr(), mode)
				if err := tlsSrv.Serve(tls.NewListener(tlsLn, panel.TLSConfig())); err != nil && err != http.ErrServerClosed {
					log.Printf("HTTPS listener stopped: %v", err)
				}
			}()
		}
	}

	// Port 80 serves ACME HTTP-01 challenges and redirects everything else to HTTPS.
	if o.HTTPPort > 0 && o.HTTPPort != o.Port && tlsOn {
		acmeLn, err := net.Listen("tcp", fmt.Sprintf("%s:%d", o.ListenAddr, o.HTTPPort))
		if err != nil {
			log.Printf("WARN: port %d unavailable (ACME HTTP-01 disabled): %v", o.HTTPPort, err)
		} else {
			fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
			})
			go func() {
				log.Printf("ACME HTTP-01 / redirect listener on %s", acmeLn.Addr())
				if err := http.Serve(acmeLn, cm.HTTPHandler(fallback)); err != nil && err != http.ErrServerClosed {
					log.Printf("port %d listener stopped: %v", o.HTTPPort, err)
				}
			}()
		}
	}

	log.Printf("mas-panel %s ready", version)
	log.Printf("  panel      : http://%s:%d/panel", o.ListenAddr, o.Port)
	log.Printf("  bootstrap  : http(s)://<your-domain>/   (irm <domain> | iex)")
	log.Printf("  data dir   : %s", o.DataDir)
	log.Printf("  cert mode  : %s (HTTPS %v)", mode, tlsOn)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	log.Printf("shutting down")
	_ = mainSrv.Close()
	return nil
}
