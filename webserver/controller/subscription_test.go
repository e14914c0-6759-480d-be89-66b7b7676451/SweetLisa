package controller

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/service"
	"github.com/gin-gonic/gin"
)

func TestServerNetTypeContextPassesContextToDNSLookup(t *testing.T) {
	original := lookupSubscriptionHost
	defer func() {
		lookupSubscriptionHost = original
	}()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	lookupSubscriptionHost = func(lookupCtx context.Context, host string) ([]string, error) {
		if host != "node.example.org" {
			t.Fatalf("lookup host = %q, want node.example.org", host)
		}
		if !errors.Is(lookupCtx.Err(), context.Canceled) {
			t.Fatalf("lookup context error = %v, want %v", lookupCtx.Err(), context.Canceled)
		}
		return nil, lookupCtx.Err()
	}

	if got := ServerNetTypeContext(ctx, "node.example.org"); got != 1|2 {
		t.Fatalf("ServerNetTypeContext returned %b, want both IPv4 and IPv6 on DNS failure", got)
	}
}

func TestGetSubscriptionAnyTLSAutocertSharelinkDoesNotUseInsecure(t *testing.T) {
	query := getSubscriptionAnyTLSQuery(t, "sni=edge.example.com")

	if got := query.Get("insecure"); got != "" {
		t.Fatalf("insecure query = %q, want absent", got)
	}
	if got, want := query.Get("sni"), "edge.example.com"; got != want {
		t.Fatalf("sni query = %q, want %q", got, want)
	}
}

func TestGetSubscriptionAnyTLSExplicitInsecureSharelinkUsesRequestedValue(t *testing.T) {
	query := getSubscriptionAnyTLSQuery(t, "sni=edge.example.com;insecure=1")

	if got, want := query.Get("insecure"), "1"; got != want {
		t.Fatalf("insecure query = %q, want %q", got, want)
	}
}

func TestGetSubscriptionAnyTLSExplicitSecureSharelinkUsesRequestedValue(t *testing.T) {
	query := getSubscriptionAnyTLSQuery(t, "sni=edge.example.com;insecure=0")

	if got, want := query.Get("insecure"), "0"; got != want {
		t.Fatalf("insecure query = %q, want %q", got, want)
	}
}

func getSubscriptionAnyTLSQuery(t *testing.T, method string) url.Values {
	t.Helper()
	setupSubscriptionControllerTestDB(t)

	const (
		userTicket   = "user-ticket"
		serverTicket = "server-ticket"
		chatID       = "chat-a"
	)
	userTicketObj, err := service.SaveTicket(nil, userTicket, model.TicketTypeUser, chatID)
	if err != nil {
		t.Fatalf("save user ticket: %v", err)
	}
	if _, err := service.SaveTicket(nil, serverTicket, model.TicketTypeServer, chatID); err != nil {
		t.Fatalf("save server ticket: %v", err)
	}
	if err := service.RegisterServer(nil, model.Server{
		Ticket: serverTicket,
		Name:   "Edge",
		Hosts:  "203.0.113.8",
		Port:   8443,
		Argument: model.Argument{
			Protocol: model.ProtocolAnyTLS,
			Method:   method,
		},
	}); err != nil {
		t.Fatalf("register server: %v", err)
	}

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/subscription", nil)
	c.Params = gin.Params{
		{Key: "Ticket", Value: userTicket},
		{Key: "flags", Value: "4,endpoint"},
	}
	c.Set("TicketObj", &userTicketObj)

	GetSubscription(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", w.Code, w.Body.String())
	}
	body, err := base64.StdEncoding.DecodeString(w.Body.String())
	if err != nil {
		t.Fatalf("decode subscription: %v", err)
	}
	var anyTLSLine string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "anytls://") {
			anyTLSLine = line
			break
		}
	}
	if anyTLSLine == "" {
		t.Fatalf("subscription has no anytls line: %q", string(body))
	}
	parsed, err := url.Parse(anyTLSLine)
	if err != nil {
		t.Fatalf("parse anytls line %q: %v", anyTLSLine, err)
	}
	return parsed.Query()
}

func setupSubscriptionControllerTestDB(t *testing.T) {
	t.Helper()

	conf := config.GetConfig()
	oldHost := conf.Host
	conf.Host = "example.org"
	t.Cleanup(func() {
		conf.Host = oldHost
	})

	if current := db.DB(); current != nil {
		_ = current.Close()
	}
	db.InitDB(t.TempDir())
	t.Cleanup(func() {
		if current := db.DB(); current != nil {
			_ = current.Close()
		}
	})
}
