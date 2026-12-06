package model

import (
	"crypto/sha1"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/daeuniverse/outbound/protocol"
	common2 "github.com/e14914c0-6759-480d-be89-66b7b7676451/BitterJohn/common"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/common"
)

const (
	BucketServer    = "server"
	MaxFailureCount = 10
	ProtocolAnyTLS  = protocol.Protocol("anytls")
)

func ProtocolValid(p protocol.Protocol) bool {
	return p.Valid() || p == ProtocolAnyTLS
}

func ProtocolWithTLS(p protocol.Protocol) bool {
	return p.WithTLS() || p == ProtocolAnyTLS
}

type Server struct {
	// Every server should have a server ticket, which should be included in each API interactions
	Ticket string
	// Name is also the proxy node name
	Name string
	// Hosts can be IPs and domains (split by ",")
	Hosts string `json:"Host"`
	// Port is shared by management and proxy
	Port int
	// Argument is used to connect and manage the server
	Argument Argument
	// BandwidthLimit is the limit of bandwidth
	BandwidthLimit BandwidthLimit
	// NoRelay is a flag to tell SweetLisa that the server do not want to be relayed
	NoRelay bool

	// FailureCount is the number of consecutive failed pings
	FailureCount int
	// LastSeen is the time of last succeed ping
	LastSeen time.Time
	// SyncNextSeen is a flag indicates the server should be sync next seen
	SyncNextSeen bool
}

type BandwidthLimit struct {
	// Deprecated (only day is valid): ResetDay is the day of every month to reset the limit of bandwidth. Zero means never reset.
	// This field should only be updated by SweetLisa after the first setup.
	ResetDay time.Time `json:",omitempty"`
	// ResetMonth indicate if this month has reset. For example, if ResetMonth = 3, reset will not happen again in March.
	ResetMonth time.Month

	// UplinkLimitGiB is the limit of uplink bandwidth in GB (keep using "GiB" in name for compatibility). Zero means no limit.
	UplinkLimitGiB int64 `json:",omitempty"`
	// DownlinkLimitGiB is the limit of downlink bandwidth in GB (keep using "GiB" in name for compatibility). Zero means no limit.
	DownlinkLimitGiB int64 `json:",omitempty"`
	// TotalLimitGiB is the limit of downlink plus uplink bandwidth in GB (keep using "GiB" in name for compatibility). Zero means no limit.
	TotalLimitGiB int64 `json:",omitempty"`

	// UplinkKiB is the "transmit bytes" in /proc/net/dev of the biggest iface.
	UplinkKiB int64 `json:",omitempty"`
	// DownlinkKiB is the "receive bytes" in /proc/net/dev of the biggest iface.
	DownlinkKiB int64 `json:",omitempty"`

	// UplinkInitialKiB is the UplinkKiB at the beginning of the every cycles.
	UplinkInitialKiB int64 `json:",omitempty"`
	// DownlinkInitialKiB is the DownlinkKiB at the beginning of the every cycles.
	DownlinkInitialKiB int64 `json:",omitempty"`
}

func (l *BandwidthLimit) Exhausted() bool {
	if l.DownlinkLimitGiB > 0 && l.DownlinkKiB >= l.DownlinkInitialKiB+1000*1000*l.DownlinkLimitGiB {
		return true
	}
	if l.UplinkLimitGiB > 0 && l.UplinkKiB >= l.UplinkInitialKiB+1000*1000*l.UplinkLimitGiB {
		return true
	}
	if l.TotalLimitGiB > 0 && l.UplinkKiB+l.DownlinkKiB >= l.UplinkInitialKiB+l.DownlinkInitialKiB+1000*1000*l.TotalLimitGiB {
		return true
	}
	return false
}

func (l *BandwidthLimit) Update(r BandwidthLimit) {
	if l.ResetDay.IsZero() {
		// (re-)initiate
		l.ResetMonth = -1
		l.UplinkInitialKiB = r.UplinkKiB
		l.DownlinkInitialKiB = r.DownlinkKiB
	} else {
		// Check the abnormally decreased traffic.
		// Re-calculate the limit.
		if r.DownlinkKiB < l.DownlinkKiB {
			usage := l.DownlinkKiB - l.DownlinkInitialKiB
			l.DownlinkInitialKiB = r.DownlinkKiB - usage
		}
		if r.UplinkKiB < l.UplinkKiB {
			usage := l.UplinkKiB - l.UplinkInitialKiB
			l.UplinkInitialKiB = r.UplinkKiB - usage
		}
	}

	l.DownlinkLimitGiB = r.DownlinkLimitGiB
	l.UplinkLimitGiB = r.UplinkLimitGiB
	l.TotalLimitGiB = r.TotalLimitGiB
	l.DownlinkKiB = r.DownlinkKiB
	l.UplinkKiB = r.UplinkKiB
	if r.ResetDay.IsZero() {
		l.ResetDay = time.Time{}
	} else {
		// 03/31 + 1 month = 05/01, 05/01 + 1 month = 06/01
		// but 03/31 + 2 months = 05/31

		// 7th and 8th months have 31 days
		l.ResetDay = time.Date(2000, 7, r.ResetDay.Day(),
			0, 0, 0, 0, r.ResetDay.Location())
	}
}

func (l *BandwidthLimit) IsTimeToReset() bool {
	now := time.Now().In(l.ResetDay.Location())
	if !l.ResetDay.IsZero() && l.ResetMonth != now.Month() && now.Day() >= l.ResetDay.Day() {
		return true
	}
	return false
}

func (l *BandwidthLimit) Reset() {
	l.UplinkInitialKiB = l.UplinkKiB
	l.DownlinkInitialKiB = l.DownlinkKiB
	now := time.Now().In(l.ResetDay.Location())
	l.ResetMonth = now.Month()
}

func GetFirstHost(hosts string) string {
	for host := range strings.SplitSeq(hosts, ",") {
		if host = strings.TrimSpace(host); host != "" {
			return host
		}
	}
	return ""
}

func GetHosts(hosts string) []string {
	var result []string
	for host := range strings.SplitSeq(hosts, ",") {
		host = strings.TrimSpace(host)
		if host == "" || slices.Contains(result, host) {
			continue
		}
		result = append(result, host)
	}
	return result
}

func GetUserArgument(serverTicket, userTicket string, mngrArg Argument) Argument {
	switch mngrArg.Protocol {
	case protocol.ProtocolShadowsocks:
		h := sha1.New()
		h.Write([]byte(serverTicket))
		h.Write([]byte(userTicket))
		b := h.Sum(nil)
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.Base62Encoder.Encode(b)[:21],
			Method:   "chacha20-ietf-poly1305",
		}
	case protocol.ProtocolVMessTCP, protocol.ProtocolVMessTlsGrpc:
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.StringToUUID5(serverTicket + ":" + userTicket),
			Method:   "serviceName=" + common2.GenServiceName([]byte(serverTicket)),
		}
	case protocol.ProtocolJuicity:
		return Argument{
			Protocol: mngrArg.Protocol,
			Username: common.StringToUUID5(serverTicket + "|uuid|" + userTicket),
			Password: common.StringToUUID5(serverTicket + ":" + userTicket),
			Method:   mngrArg.Method,
		}
	case ProtocolAnyTLS:
		h := sha1.New()
		h.Write([]byte(serverTicket))
		h.Write([]byte(userTicket))
		b := h.Sum(nil)
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.Base62Encoder.Encode(b)[:21],
			Method:   mngrArg.Method,
		}
	default:
		return Argument{Protocol: protocol.ProtocolShadowsocks}
	}
}

func GetRelayUserArgument(serverTicket, relayTicket, userTicket string, mngrArg Argument) Argument {
	switch mngrArg.Protocol {
	case protocol.ProtocolShadowsocks:
		h := sha1.New()
		h.Write([]byte(serverTicket))
		h.Write([]byte(relayTicket))
		h.Write([]byte(userTicket))
		b := h.Sum(nil)
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.Base62Encoder.Encode(b)[:21],
			Method:   "chacha20-ietf-poly1305",
		}
	case protocol.ProtocolVMessTCP, protocol.ProtocolVMessTlsGrpc:
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.StringToUUID5(serverTicket + ":" + relayTicket + ":" + userTicket),
			Method:   "serviceName=" + common2.GenServiceName([]byte(relayTicket)),
		}
	case protocol.ProtocolJuicity:
		return Argument{
			Protocol: mngrArg.Protocol,
			Username: common.StringToUUID5(serverTicket + "|uuid|" + relayTicket + "|uuid|" + userTicket),
			Password: common.StringToUUID5(serverTicket + ":" + relayTicket + ":" + userTicket),
			Method:   mngrArg.Method,
		}
	case ProtocolAnyTLS:
		h := sha1.New()
		h.Write([]byte(serverTicket))
		h.Write([]byte(relayTicket))
		h.Write([]byte(userTicket))
		b := h.Sum(nil)
		return Argument{
			Protocol: mngrArg.Protocol,
			Password: common.Base62Encoder.Encode(b)[:21],
			Method:   mngrArg.Method,
		}
	default:
		return Argument{Protocol: protocol.ProtocolShadowsocks}
	}
}

type Argument struct {
	// Required
	Protocol protocol.Protocol `json:",omitempty"`
	// Optional
	Username string `json:",omitempty"`
	// Required
	Password string `json:",omitempty"`
	// Optional
	Method string `json:",omitempty"`
}

func (a Argument) Hash() string {
	h := sha1.New()
	v := reflect.ValueOf(a)
	for i := 0; i < v.NumField(); i++ {
		field := v.Field(i)
		h.Write([]byte(fmt.Sprint(field.Interface())))
	}
	return common.Base95Encoder.Encode(h.Sum(nil))
}

func (a Argument) InfoHash() string {
	h := sha1.New()
	v := reflect.ValueOf(a)
	for i := 0; i < v.NumField(); i++ {
		// The Password is for SweetLisa and mutable.
		if v.Type().Field(i).Name == "Password" {
			continue
		}
		field := v.Field(i)
		h.Write([]byte(fmt.Sprint(field.Interface())))
	}
	return common.Base95Encoder.Encode(h.Sum(nil))
}
