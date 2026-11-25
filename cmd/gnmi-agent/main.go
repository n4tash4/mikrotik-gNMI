// gnmi-agent serves gNMI over TLS and proxies a few OpenConfig leaves to the
// RouterOS REST API.
package main

import (
	"crypto/tls"
	"log"
	"net"
	"os"
	"os/signal"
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
	certFile := env("TLS_CERT", "/certs/tls.crt")
	keyFile := env("TLS_KEY", "/certs/tls.key")
	rosURL := must("ROUTEROS_URL")
	rosUser := must("ROUTEROS_USER")
	rosPass := must("ROUTEROS_PASSWORD")
	gnmiUser := must("GNMI_USERNAME")
	gnmiPass := must("GNMI_PASSWORD")
	insecure := os.Getenv("ROUTEROS_INSECURE_TLS") == "1"

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		log.Fatalf("load TLS key pair: %v", err)
	}
	creds := credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})

	opts := append([]grpc.ServerOption{grpc.Creds(creds)}, gnmisrv.BasicAuth(gnmiUser, gnmiPass)...)
	gs := grpc.NewServer(opts...)
	pb.RegisterGNMIServer(gs, gnmisrv.New(routeros.New(rosURL, rosUser, rosPass, insecure)))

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
	log.Printf("gnmi-agent listening on %s", listen)
	if err := gs.Serve(lis); err != nil {
		log.Fatal(err)
	}
}
