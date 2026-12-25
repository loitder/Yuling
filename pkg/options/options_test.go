package options_test

import (
	"testing"
	"time"

	"github.com/spf13/pflag"

	pkgoptions "github.com/loitder/yuling/pkg/options"
)

func TestHTTPOptionsValidationAndFlags(t *testing.T) {
	o := pkgoptions.NewHTTPOptions("127.0.0.1:8080", pkgoptions.WithHTTPListenUsage("HTTP listen addr"))
	fs := pflag.NewFlagSet("http", pflag.ContinueOnError)
	o.AddFlags(fs)

	if err := fs.Parse([]string{"--http.addr", " 0.0.0.0:9000 ", "--http.read-header-timeout", "3s"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	if err := o.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if o.Addr != "0.0.0.0:9000" || o.ReadHeaderTimeout != 3*time.Second {
		t.Fatalf("unexpected parsed options: %+v", o)
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	o.Addr = "invalid-addr"
	o.ShutdownTimeout = 0
	if err := o.Validate(); err == nil {
		t.Fatal("expected validation error for bad addr and zero timeout")
	}
}

func TestGRPCOptionsPrefixAndValidation(t *testing.T) {
	o := pkgoptions.NewGRPCOptions(
		"127.0.0.1:9080",
		pkgoptions.WithGRPCPrefix("cluster-grpc"),
		pkgoptions.WithGRPCListenUsage("Cluster gRPC listen"),
	)
	fs := pflag.NewFlagSet("grpc", pflag.ContinueOnError)
	o.AddFlags(fs)

	if err := fs.Parse([]string{"--cluster-grpc.endpoint", " unix:///tmp/cluster.sock ", "--cluster-grpc.shutdown-timeout", "4s"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	if err := o.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if o.Endpoint != "unix:///tmp/cluster.sock" || o.ShutdownTimeout != 4*time.Second {
		t.Fatalf("unexpected parsed options: %+v", o)
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	o.Endpoint = ""
	if err := o.Validate(); err == nil {
		t.Fatal("expected error for empty gRPC endpoint")
	}
}
