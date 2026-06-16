package sharing_link

import (
	"net"
	"net/url"
	"strconv"

	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/common"
)

type AnyTLS struct {
	Name          string
	Server        string
	Port          int
	Password      string
	Sni           string
	Insecure      *bool
	AllowInsecure bool
}

func (t *AnyTLS) ExportToURL() string {
	u := &url.URL{
		Scheme:   "anytls",
		User:     url.User(t.Password),
		Host:     net.JoinHostPort(t.Server, strconv.Itoa(t.Port)),
		Path:     "/",
		Fragment: t.Name,
	}
	q := u.Query()
	if t.Insecure != nil {
		if *t.Insecure {
			q.Set("insecure", "1")
		} else {
			q.Set("insecure", "0")
		}
	} else if t.AllowInsecure {
		q.Set("insecure", "1")
	}
	common.SetValue(&q, "sni", t.Sni)
	u.RawQuery = q.Encode()
	return u.String()
}
