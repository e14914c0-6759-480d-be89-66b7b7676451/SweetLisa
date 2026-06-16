package sharing_link

import "testing"

func TestAnyTLSExportToURLOmitsInsecureByDefault(t *testing.T) {
	link := AnyTLS{
		Name:     "Edge",
		Server:   "203.0.113.8",
		Port:     8443,
		Password: "secret-password",
		Sni:      "edge.example.com",
	}

	if got, want := link.ExportToURL(), "anytls://secret-password@203.0.113.8:8443/?sni=edge.example.com#Edge"; got != want {
		t.Fatalf("ExportToURL() = %q, want %q", got, want)
	}
}

func TestAnyTLSExportToURLAllowsExplicitInsecure(t *testing.T) {
	insecure := true
	link := AnyTLS{
		Name:     "Edge",
		Server:   "203.0.113.8",
		Port:     8443,
		Password: "secret-password",
		Sni:      "edge.example.com",
		Insecure: &insecure,
	}

	if got, want := link.ExportToURL(), "anytls://secret-password@203.0.113.8:8443/?insecure=1&sni=edge.example.com#Edge"; got != want {
		t.Fatalf("ExportToURL() = %q, want %q", got, want)
	}
}

func TestAnyTLSExportToURLAllowsExplicitSecure(t *testing.T) {
	insecure := false
	link := AnyTLS{
		Name:     "Edge",
		Server:   "203.0.113.8",
		Port:     8443,
		Password: "secret-password",
		Sni:      "edge.example.com",
		Insecure: &insecure,
	}

	if got, want := link.ExportToURL(), "anytls://secret-password@203.0.113.8:8443/?insecure=0&sni=edge.example.com#Edge"; got != want {
		t.Fatalf("ExportToURL() = %q, want %q", got, want)
	}
}

func TestAnyTLSExportToURLRetainsLegacyAllowInsecure(t *testing.T) {
	link := AnyTLS{
		Name:          "Edge",
		Server:        "203.0.113.8",
		Port:          8443,
		Password:      "secret-password",
		Sni:           "edge.example.com",
		AllowInsecure: true,
	}

	if got, want := link.ExportToURL(), "anytls://secret-password@203.0.113.8:8443/?insecure=1&sni=edge.example.com#Edge"; got != want {
		t.Fatalf("ExportToURL() = %q, want %q", got, want)
	}
}
