// gnmi-agent serves gNMI over TLS. Each request names a device in
// Prefix.Target; the agent calls that device's RouterOS REST API over HTTPS,
// using the caller's own username and password.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"log"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnoi/system"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/n4tash4/mikrotik-gNMI/internal/audit"
	"github.com/n4tash4/mikrotik-gNMI/internal/gnmisrv"
	"github.com/n4tash4/mikrotik-gNMI/internal/gnoisrv"
	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
	"github.com/n4tash4/mikrotik-gNMI/internal/tlsreload"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func must(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("environment variable %s is required", k)
	}
	return v
}

func main() {
	listen := env("GNMI_LISTEN", ":9339")
	reload := 60
	if v := os.Getenv("TLS_RELOAD_SECONDS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			log.Fatalf("TLS_RELOAD_SECONDS must be a positive number")
		}
		reload = n
	}
	certs, err := tlsreload.New(env("TLS_CERT", "/certs/tls.crt"), env("TLS_KEY", "/certs/tls.key"), time.Duration(reload)*time.Second)
	if err != nil {
		log.Fatalf("TLS certificate: %v", err)
	}

	var allow []netip.Prefix
	for _, s := range strings.Split(must("ALLOW_CIDRS"), ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			log.Fatalf("ALLOW_CIDRS: %v", err)
		}
		allow = append(allow, p.Masked())
	}

	fleet := &routeros.Fleet{Domain: must("TARGET_DOMAIN"), Port: env("TARGET_PORT", "443"), Allow: allow}
	if f := os.Getenv("ROUTEROS_CA_FILE"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			log.Fatalf("ROUTEROS_CA_FILE: %v", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			log.Fatalf("ROUTEROS_CA_FILE: no certificates found in %s", f)
		}
		fleet.Roots = pool
	}

	gnmi := gnmisrv.New(fleet)
	if v := os.Getenv("GNMI_ONCHANGE_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < gnmi.MinSampleInterval {
			log.Fatalf("GNMI_ONCHANGE_INTERVAL must be a duration of at least %s, for example 10s", gnmi.MinSampleInterval)
		}
		gnmi.OnChangeInterval = d
	}
	if v := os.Getenv("GNMI_MONITOR_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			log.Fatal("GNMI_MONITOR_TTL must be a duration of zero or more, for example 30s; 0 turns the cache off")
		}
		gnmi.MonitorTTL = d
	}
	audits := slog.New(slog.NewTextHandler(os.Stdout, nil))
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{
			GetCertificate: certs.GetCertificate,
			MinVersion:     tls.VersionTLS12,
		})),
		grpc.ChainUnaryInterceptor(audit.Unary(audits)),
		grpc.ChainStreamInterceptor(audit.Stream(audits)),
	)
	pb.RegisterGNMIServer(gs, gnmi)
	system.RegisterSystemServer(gs, &gnoisrv.Server{
		Dial: func(target, user, pass string) (gnoisrv.Device, error) {
			c, err := fleet.Client(target, user, pass)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		ErrStatus: gnmisrv.ErrorStatus,
	})

	lis, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
		<-c
		gs.GracefulStop()
	}()
	log.Printf("gnmi-agent listening on %s; targets *.%s allowed in %v", listen, fleet.Domain, allow)
	if err := gs.Serve(lis); err != nil {
		log.Fatal(err)
	}
}
