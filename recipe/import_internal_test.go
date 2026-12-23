package recipe

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

type redirectOnceTransport struct {
	redirectTo string
	next       http.RoundTripper
	called     int
}

func (rt *redirectOnceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.called++
	if rt.called == 1 {
		resp := &http.Response{
			StatusCode: http.StatusFound,
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    req,
		}
		resp.Header.Set("Location", rt.redirectTo)
		return resp, nil
	}
	return rt.next.RoundTrip(req)
}

func TestSafeImportClientBlocksRedirectToLoopback(t *testing.T) {
	client := newSafeImportClient()
	client.Transport = &redirectOnceTransport{
		redirectTo: "http://127.0.0.1:8080/admin",
		next:       client.Transport,
	}

	_, err := ImportFromURL(context.Background(), "https://public.example/recipe", client)
	if !errors.Is(err, ErrImportBlocked) {
		t.Fatalf("redirect to loopback error = %v, want ErrImportBlocked", err)
	}
}

func TestSafeImportClientBlocksNonHTTPRedirect(t *testing.T) {
	client := newSafeImportClient()
	client.Transport = &redirectOnceTransport{
		redirectTo: "file:///etc/passwd",
		next:       client.Transport,
	}

	_, err := ImportFromURL(context.Background(), "https://public.example/recipe", client)
	if !errors.Is(err, ErrImportBlocked) {
		t.Fatalf("redirect to file:// error = %v, want ErrImportBlocked", err)
	}
}
