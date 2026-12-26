package pipe

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// two returns both ends of a connection made of plain streams, as exec gives.
func two() (a, b *Conn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return New(r1, w2, func() { r1.Close(); w2.Close() }), New(r2, w1, func() { r2.Close(); w1.Close() })
}

func TestManyHostsShareOneConnection(t *testing.T) {
	here, there := two()
	go Serve(context.Background(), there, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s", r.Host, r.URL.Path, b)
	}))
	tr := Transport(here)
	for _, host := range []string{"hello", "models", "web"} {
		r, _ := http.NewRequest("POST", "http://"+host+"/x", strings.NewReader("body"))
		res, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(host, err)
		}
		if b, _ := io.ReadAll(res.Body); string(b) != host+" /x body" {
			t.Errorf("%s: got %q", host, b)
		}
	}
}

// Requests that arrive together, before the connection is open, all get through.
func TestTogetherAtTheStart(t *testing.T) {
	for range 20 {
		here, there := two()
		go Serve(context.Background(), there, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		tr := Transport(here)
		errs := make(chan error)
		for range 8 {
			go func() {
				r, _ := http.NewRequest("GET", "http://models/", nil)
				res, err := tr.RoundTrip(r)
				if err == nil {
					res.Body.Close()
				}
				errs <- err
			}()
		}
		for range 8 {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		here.Close()
	}
}

// A tunnel sends and receives at the same time.
func TestBothWaysAtOnce(t *testing.T) {
	here, there := two()
	go Serve(context.Background(), there, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := http.NewResponseController(w)
		out.Flush()
		buf := make([]byte, 16)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				w.Write([]byte(strings.ToUpper(string(buf[:n]))))
				out.Flush()
			}
			if err != nil {
				return
			}
		}
	}))
	in, send := io.Pipe()
	r, _ := http.NewRequest("POST", "http://web/", in)
	res, err := Transport(here).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"one", "three", "seven"} {
		io.WriteString(send, w)
		b := make([]byte, len(w))
		if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != strings.ToUpper(w) {
			t.Fatalf("sent %q, got %q %v", w, b, err)
		}
	}
	send.Close()
	if b, err := io.ReadAll(res.Body); err != nil || len(b) > 0 {
		t.Errorf("after the end: %q %v", b, err)
	}
}

func TestLossIsNoticed(t *testing.T) {
	here, there := two()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- Serve(ctx, there, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	}()
	tr := Transport(here)
	r, _ := http.NewRequest("GET", "http://hello/", nil)
	if _, err := tr.RoundTrip(r); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case <-here.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the other end does not know")
	}
	if err := <-ended; err != context.Canceled {
		t.Errorf("Serve returned %v", err)
	}
	if _, err := tr.RoundTrip(r); err == nil {
		t.Error("a request over a closed pipe worked")
	}
}
