package nodeclient_test

import (
	"testing"

	"github.com/loitder/yuling/internal/nodeclient"
)

func FuzzParseEndpoint(f *testing.F) {
	f.Add("/var/lib/yuling/run/ylet.sock")
	f.Add("unix:///var/lib/yuling/run/ylet.sock")
	f.Add("grpc://10.0.1.11:9090")
	f.Add("tcp://127.0.0.1:9090")
	f.Add("10.0.1.11:9090")
	f.Add("://bad")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		normalized, target, err := nodeclient.ParseEndpoint(raw)
		if err != nil {
			return
		}
		if normalized == "" || target == "" {
			t.Fatalf("ParseEndpoint(%q) returned empty output without error: (%q, %q)", raw, normalized, target)
		}
		againNorm, againTarget, err := nodeclient.ParseEndpoint(normalized)
		if err != nil || againNorm != normalized || againTarget != target {
			t.Fatalf("non-idempotent ParseEndpoint: %q -> (%q, %q) -> (%q, %q, %v)", raw, normalized, target, againNorm, againTarget, err)
		}
	})
}
