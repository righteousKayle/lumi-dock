package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lumi-dock/lumi-dock/hub/internal/api"
	"github.com/lumi-dock/lumi-dock/hub/internal/hub"
	"github.com/lumi-dock/lumi-dock/hub/internal/mdns"
	"github.com/lumi-dock/lumi-dock/hub/internal/store"
	"github.com/lumi-dock/lumi-dock/hub/internal/tlsutil"
)

func main() {
	var (
		addr               = flag.String("addr", "0.0.0.0:8443", "main HTTPS (or HTTP with --insecure-http) listen address")
		onboardingAddr     = flag.String("http-onboarding-addr", "0.0.0.0:8080", "plain HTTP CA onboarding listen address (empty to disable; ignored when --insecure-http)")
		dataDir            = flag.String("data-dir", "./data/hub", "directory for hub SQLite DB and TLS certificates")
		defaultTargetDir   = flag.String("default-target-dir", "./recordings", "default local archive directory registered on first run")
		insecureHTTP       = flag.Bool("insecure-http", false, "run main server over plain HTTP/WS instead of HTTPS/WSS (for LAN dev/testing without CA install)")
		webDir             = flag.String("web-dir", "", "optional override directory for web console static files (default uses embedded dist)")
		noMDNS             = flag.Bool("no-mdns", false, "disable LAN mDNS advertisement")
		publicHost         = flag.String("public-host", "", "optional explicit LAN IP/hostname advertised in URLs and TLS SAN")
		clockSyncInterval  = flag.Duration("clock-sync-interval", 60*time.Second, "interval between during-recording NTP clock sync pings")
	)
	flag.Parse()

	absDataDir, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Fatalf("resolve data-dir: %v", err)
	}
	if err := os.MkdirAll(absDataDir, 0o755); err != nil {
		log.Fatalf("create data-dir: %v", err)
	}

	st, err := store.Open(filepath.Join(absDataDir, "hub.db"))
	if err != nil {
		log.Fatalf("open hub sqlite: %v", err)
	}
	defer st.Close()

	// Ensure default local archive target exists on first boot
	existingTargets, err := st.ListArchiveTargets()
	if err != nil {
		log.Fatalf("list archive targets: %v", err)
	}
	if len(existingTargets) == 0 {
		absTargetDir, _ := filepath.Abs(*defaultTargetDir)
		_ = os.MkdirAll(absTargetDir, 0o755)
		_ = st.UpsertArchiveTarget(&store.ArchiveTarget{
			TargetID: "tgt_local_default",
			Name:     "本机默认归档目录",
			Kind:     "local",
			RootPath: absTargetDir,
		})
	}

	_, portStr, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("invalid --addr %q: %v", *addr, err)
	}
	port, _ := strconv.Atoi(portStr)

	hostForURL := *publicHost
	if hostForURL == "" {
		hostForURL = tlsutil.PreferredLANIP()
	}

	scheme := "https"
	var tlsBundle *tlsutil.Bundle
	var serverFP string
	if *insecureHTTP {
		scheme = "http"
	} else {
		var extraHosts []string
		if *publicHost != "" {
			extraHosts = append(extraHosts, *publicHost)
		}
		tlsBundle, err = tlsutil.EnsureBundle(filepath.Join(absDataDir, "certs"), extraHosts)
		if err != nil {
			log.Fatalf("init local CA/TLS bundle: %v", err)
		}
		serverFP = tlsBundle.ServerFingerprint
	}

	publicURL := fmt.Sprintf("%s://%s:%d", scheme, hostForURL, port)

	coord, err := hub.NewCoordinator(st, serverFP, scheme, publicURL, *clockSyncInterval)
	if err != nil {
		log.Fatalf("init coordinator: %v", err)
	}
	defer coord.Close()

	apiSrv := api.NewServer(coord, tlsBundle, *insecureHTTP, publicURL, *webDir)

	mainHTTP := &http.Server{
		Addr:              *addr,
		Handler:           apiSrv.MainHandler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	var onboardingHTTP *http.Server
	if !*insecureHTTP && strings.TrimSpace(*onboardingAddr) != "" {
		onboardingHTTP = &http.Server{
			Addr:              *onboardingAddr,
			Handler:           apiSrv.OnboardingHTTPHandler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		go func() {
			log.Printf("[hub] CA onboarding HTTP listening on http://%s (LAN: http://%s:%s)", *onboardingAddr, hostForURL, extractPort(*onboardingAddr))
			if err := onboardingHTTP.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[hub] onboarding HTTP error: %v", err)
			}
		}()
	}

	var mdnsAdv *mdns.Advertiser
	if !*noMDNS {
		hn, _ := os.Hostname()
		if hn == "" {
			hn = "lumi-dock-hub"
		}
		mdnsAdv = mdns.Start("lumi-dock-"+hn, port, coord.HubID, scheme, serverFP)
		defer mdnsAdv.Shutdown()
	}

	go func() {
		log.Printf("============================================================")
		log.Printf("lumi-dock Hub v%s started (hubId=%s)", hub.HubVersion, coord.HubID)
		log.Printf("  Local Admin Console : %s://127.0.0.1:%d", scheme, port)
		log.Printf("  LAN Console URL     : %s", publicURL)
		if !*insecureHTTP {
			log.Printf("  Server TLS SHA-256  : %s", serverFP)
			log.Printf("  Server SAS Code     : %s", tlsBundle.SASCode)
		} else {
			log.Printf("  Transport Mode      : INSECURE LAN HTTP (--insecure-http)")
		}
		log.Printf("============================================================")

		var serveErr error
		if *insecureHTTP {
			serveErr = mainHTTP.ListenAndServe()
		} else {
			mainHTTP.TLSConfig = tlsBundle.TLSConfig
			serveErr = mainHTTP.ListenAndServeTLS("", "")
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			log.Fatalf("[hub] listen failed: %v", serveErr)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Printf("[hub] shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = mainHTTP.Shutdown(ctx)
	if onboardingHTTP != nil {
		_ = onboardingHTTP.Shutdown(ctx)
	}
}

func extractPort(addr string) string {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return p
}
