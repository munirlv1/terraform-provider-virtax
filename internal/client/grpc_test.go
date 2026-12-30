package client

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDialTarget(t *testing.T) {
	target, creds, err := dialTarget(Config{Endpoint: "api.example.com"})
	if err != nil || target != "api.example.com:7400" || creds.Info().SecurityProtocol != "insecure" {
		t.Fatalf("bare host = %q %v %v, want plain gRPC on 7400", target, creds.Info(), err)
	}
	target, _, err = dialTarget(Config{Endpoint: "10.0.0.10:9999"})
	if err != nil || target != "10.0.0.10:9999" {
		t.Fatalf("host:port = %q, %v", target, err)
	}
	target, creds, err = dialTarget(Config{Endpoint: "https://api.example.com/"})
	if err != nil || target != "api.example.com:443" || creds.Info().SecurityProtocol != "tls" {
		t.Fatalf("https = %q %v %v", target, creds.Info(), err)
	}
	target, creds, err = dialTarget(Config{Endpoint: "https://api.example.com:8443"})
	if err != nil || target != "api.example.com:8443" || creds.Info().SecurityProtocol != "tls" {
		t.Fatalf("https host:port = %q %v %v", target, creds.Info(), err)
	}
	target, _, err = dialTarget(Config{Endpoint: "https://[::1]:8443"})
	if err != nil || target != "[::1]:8443" {
		t.Fatalf("https [::1]:port = %q, %v", target, err)
	}
	// Hostile or mistyped endpoints are refused at dial time, before any
	// call: empty hosts, out-of-range ports, userinfo, query, fragment.
	for _, bad := range []string{
		"", "https://", "https:///x", "https://:443",
		"https://user:pass@host", "https://host?x=1", "https://host#frag",
		"https://host:0", "https://host:99999", "https://host:abc",
		"user@host", "host:0", "host:99999", "host:abc", "https://host/path",
		"grpc://host",
	} {
		if _, _, err := dialTarget(Config{Endpoint: bad}); err == nil {
			t.Errorf("dialTarget(%q) succeeded, want an error", bad)
		}
	}
	// The benign spellings still dial.
	for _, good := range []string{"host", "10.0.0.10", "host:7400"} {
		if _, _, err := dialTarget(Config{Endpoint: good}); err != nil {
			t.Errorf("dialTarget(%q) failed: %v", good, err)
		}
	}
}

// A present-but-empty collection reaches the server, so labels = {} and
// tags = [] clear; a nil one leaves the cluster's value alone.
func TestDescribedEmptyCollections(t *testing.T) {
	d := described(Described{Labels: map[string]string{}, Tags: []string{}})
	if d.Labels == nil || len(d.Labels.Labels) != 0 || d.Tags == nil || len(d.Tags.Tags) != 0 {
		t.Fatalf("empty collections = %+v, want present wrappers", d)
	}
	if d := described(Described{}); d.Name != nil || d.Labels != nil || d.Tags != nil {
		t.Fatalf("unset collections = %+v, want nothing sent", d)
	}
	empty := ""
	if d := described(Described{Name: &empty}); d.Name == nil || *d.Name != "" {
		t.Fatalf("empty name = %v, want a present empty name", d.Name)
	}
}

// E2: only transient statuses are repeated.
func TestTransient(t *testing.T) {
	for code, want := range map[codes.Code]bool{
		codes.Unavailable:       true,
		codes.DeadlineExceeded:  true,
		codes.ResourceExhausted: true,
		codes.NotFound:          false,
		codes.InvalidArgument:   false,
		codes.PermissionDenied:  false,
	} {
		if got := transient(status.Error(code, "x")); got != want {
			t.Errorf("transient(%v) = %v, want %v", code, got, want)
		}
	}
	if transient(errors.New("plain")) {
		t.Error("a non-gRPC error was taken as transient")
	}
}

// call retries a transient failure and gives up after four tries; a
// non-transient one fails at once, so a read wrapper never repeats a real error.
func TestCallRetries(t *testing.T) {
	var tries int
	flaky := func() (int, error) { tries++; return tries, status.Error(codes.Unavailable, "x") }
	if _, err := call(context.Background(), flaky); transient(err) == false || tries != 4 {
		t.Fatalf("transient: tries=%d err=%v, want 4 then the error", tries, err)
	}
	tries = 0
	real := func() (int, error) { tries++; return 0, status.Error(codes.NotFound, "gone") }
	if _, err := call(context.Background(), real); err == nil || tries != 1 {
		t.Fatalf("non-transient: tries=%d err=%v, want 1 and the error", tries, err)
	}
}
