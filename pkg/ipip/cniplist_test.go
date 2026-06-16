package ipip

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type trackingReadCloser struct {
	*strings.Reader
	closed bool
}

func (r *trackingReadCloser) Close() error {
	r.closed = true
	return nil
}

func TestUpdateCNListClosesSuccessfulResponseBody(t *testing.T) {
	restoreCNListRanger(t)

	const url = "https://example.test/china_ip_list.txt"
	body := &trackingReadCloser{Reader: strings.NewReader("198.51.100.0/24\n")}
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != url {
				t.Fatalf("request URL = %q, want %q", req.URL.String(), url)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       body,
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	}

	updateCNList(context.Background(), client, url)

	if !body.closed {
		t.Fatal("response body was not closed")
	}
	if !IsChinaIPLookupTable("198.51.100.42") {
		t.Fatal("updated CN list does not contain refreshed CIDR")
	}
}

func TestUpdateCNListClosesResponseBodyOnParseError(t *testing.T) {
	restoreCNListRanger(t)

	body := &trackingReadCloser{Reader: strings.NewReader("invalid-cidr\n")}
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       body,
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	}

	updateCNList(context.Background(), client, "https://example.test/china_ip_list.txt")

	if !body.closed {
		t.Fatal("response body was not closed")
	}
}

func TestCNListHTTPClientHasTimeout(t *testing.T) {
	if cnListHTTPClient.Timeout <= 0 {
		t.Fatal("CN list HTTP client must have a timeout")
	}
}

func restoreCNListRanger(tb *testing.T) {
	tb.Helper()

	muCNList.Lock()
	old := t
	muCNList.Unlock()

	tb.Cleanup(func() {
		muCNList.Lock()
		t = old
		muCNList.Unlock()
	})
}
