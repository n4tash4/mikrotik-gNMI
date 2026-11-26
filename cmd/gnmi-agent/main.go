// gnmi-agent serves gNMI over TLS. Each request names a device in
// Prefix.Target; the agent calls that device's RouterOS REST API over HTTPS,
// using the caller's own username and password.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	pb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/n4tash4/mikrotik-gNMI/internal/gnmisrv"
	"github.com/n4tash4/mikrotik-gNMI/internal/routeros"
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
	cert, err := tls.LoadX509KeyPair(env("TLS_CERT", "/certs/tls.crt"), env("TLS_KEY", "/certs/tls.key"))
	if err != nil {
		log.Fatalf("load TLS key pair: %v", err)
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

	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})))
	pb.RegisterGNMIServer(gs, gnmisrv.New(fleet))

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
