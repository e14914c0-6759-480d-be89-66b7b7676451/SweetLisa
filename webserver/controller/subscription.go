package controller

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/daeuniverse/outbound/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/BitterJohn/server"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/common"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model/sharing_link"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/log"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/service"
	"github.com/gin-gonic/gin"
	"github.com/rs/dnscache"
)

const PasswordReserve = "__SWEETLISA__"

const subscriptionFanOutLimit = 32

var cachedResolver = dnscache.Resolver{}
var lookupSubscriptionHost = cachedResolver.LookupHost

func NameToShow(server *model.Server, showQuota bool, noQuota bool) string {
	remaining := make([]int64, 0, 3)
	if server.BandwidthLimit.TotalLimitGiB > 0 {
		remaining = append(remaining, server.BandwidthLimit.TotalLimitGiB*1000*1000-
			(server.BandwidthLimit.UplinkKiB-server.BandwidthLimit.UplinkInitialKiB)-
			(server.BandwidthLimit.DownlinkKiB-server.BandwidthLimit.DownlinkInitialKiB))
	}
	if server.BandwidthLimit.UplinkLimitGiB+server.BandwidthLimit.DownlinkLimitGiB > 0 {
		var r int64
		if server.BandwidthLimit.UplinkLimitGiB > 0 {
			r += server.BandwidthLimit.UplinkLimitGiB*1000*1000 - (server.BandwidthLimit.UplinkKiB - server.BandwidthLimit.UplinkInitialKiB)
		}
		if server.BandwidthLimit.DownlinkLimitGiB > 0 {
			r += server.BandwidthLimit.DownlinkLimitGiB*1000*1000 - (server.BandwidthLimit.DownlinkKiB - server.BandwidthLimit.DownlinkInitialKiB)
		}
		remaining = append(remaining, r)
	}
	if len(remaining) == 0 {
		return server.Name
	}
	sort.Slice(remaining, func(i, j int) bool {
		return remaining[i] < remaining[j]
	})
	if remaining[0] < 0 {
		remaining[0] = 0
	}
	fRemainingGiB := float64(remaining[0]) / 1024 / 1024
	// do not show if there is adequate bandwidth
	if noQuota || (fRemainingGiB > 500 && !showQuota) {
		return server.Name
	}
	fields := regexp.MustCompile(`^\[(.+)]\s*(.+)$`).FindStringSubmatch(server.Name)
	if len(fields) == 3 {
		// [100Mbps] Racknerd -> [100Mbps 472.7GiB] Racknerd
		return fmt.Sprintf("[%v %.1fGB] %v", fields[1], fRemainingGiB, fields[2])
	}
	// Racknerd -> [472.7GiB] Racknerd
	return fmt.Sprintf("[%.1fGB] %v", fRemainingGiB, server.Name)
}

// GetSubscription returns the user's subscription
func GetSubscription(c *gin.Context) {
	ticket := c.Param("Ticket")
	ticObj := c.MustGet("TicketObj").(*model.Ticket)
	switch ticObj.Type {
	case model.TicketTypeUser, model.TicketTypeRelay:
	default:
		ResponseError(c, fmt.Errorf("bad request"))
		return
	}
	// get servers
	servers, err := service.GetServersByChatIdentifier(nil, ticObj.ChatIdentifier, true)
	if err != nil {
		ResponseError(c, err)
		return
	}
	sort.Slice(servers, func(i, j int) bool {
		return servers[i].Name < servers[j].Name
	})

	// parse flags
	flags := strings.Split(c.Param("flags"), ",")
	var v4v6Mask uint8
	var typeMask uint8
	var showQuota bool
	var noQuota bool
	for _, flag := range flags {
		switch flag {
		case "4":
			v4v6Mask |= 1 << 0
		case "6":
			v4v6Mask |= 1 << 1
		case "quota":
			showQuota = true
		case "noquota":
			noQuota = true
		case "endpoint":
			typeMask |= 1 << 0
		case "relay":
			typeMask |= 1 << 1
		}
	}
	if v4v6Mask == 0 {
		v4v6Mask = 1 | 2
	}
	if typeMask == 0 {
		typeMask = 1 | 2
	}

	// generate sharing link
	var relays []model.Server
	var svrs []model.Server
	for _, server := range servers {
		if server.FailureCount >= model.MaxFailureCount {
			// do not return disconnected server
			continue
		}
		svrTic, err := service.GetValidTicketObj(nil, server.Ticket)
		if err != nil {
			log.Warn("GetSubscription: GetValidTicketObj: %v", err)
			continue
		}
		switch svrTic.Type {
		case model.TicketTypeRelay:
			relays = append(relays, server)
		case model.TicketTypeServer:
			svrs = append(svrs, server)
		}
	}
	sort.Slice(svrs, func(i, j int) bool {
		return svrs[i].Name < svrs[j].Name
	})
	sort.Slice(relays, func(i, j int) bool {
		return relays[i].Name < relays[j].Name
	})

	maxCnt := 1 // alert node
	cnt := 1
	for _, svr := range svrs {
		maxCnt += len(strings.Split(svr.Hosts, ","))
	}
	for _, relay := range relays {
		for _, svr := range svrs {
			if svr.NoRelay {
				continue
			}
			maxCnt += len(strings.Split(relay.Hosts, ","))
		}
	}
	var mutex sync.Mutex
	lines := make([]string, maxCnt)

	alert := sharing_link.SIP002{
		Name:     fmt.Sprintf("ExpireAt: %v", ticObj.ExpireAt.Format("2006-01-02 15:04 MST")),
		Server:   "127.0.0.1",
		Port:     1024,
		Password: PasswordReserve,
		Cipher:   "chacha20-ietf-poly1305",
		Plugin:   sharing_link.SIP003{},
	}
	lines[0] = alert.ExportToURL()

	var wg sync.WaitGroup
	ctx := c.Request.Context()
	subscriptionFanOut := make(chan struct{}, subscriptionFanOutLimit)
	runSubscriptionTask := func(fn func()) {
		subscriptionFanOut <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				<-subscriptionFanOut
			}()
			fn()
		}()
	}

	if (typeMask & 1) == 1 {
		for i, svr := range svrs {
			arg := model.GetUserArgument(svr.Ticket, ticket, svr.Argument)
			hosts := strings.Split(svr.Hosts, ",")
			for _, host := range hosts {
				cntForLine := cnt
				hostForLine := host
				svrForLine := &svrs[i]
				runSubscriptionTask(func() {
					// it costs time
					if !ValidNetworkContext(ctx, hostForLine, v4v6Mask) {
						return
					}
					//log.Trace("svr: protocol: %v, host: %v, passwd: %v", arg.Protocol, host, arg.Password)
					switch arg.Protocol {
					case protocol.ProtocolShadowsocks:
						//log.Trace("shadowsocks")
						s := sharing_link.SIP002{
							Name:     NameToShow(svrForLine, showQuota, noQuota),
							Server:   hostForLine,
							Port:     svrForLine.Port,
							Password: arg.Password,
							Cipher:   arg.Method,
							Plugin:   sharing_link.SIP003{},
						}
						mutex.Lock()
						lines[cntForLine] = s.ExportToURL()
						mutex.Unlock()
					case protocol.ProtocolVMessTCP:
						//log.Trace("vmess")
						s := sharing_link.V2RayN{
							Ps:   NameToShow(svrForLine, showQuota, noQuota),
							Add:  hostForLine,
							Port: strconv.Itoa(svrForLine.Port),
							ID:   arg.Password,
							Aid:  "0",
							Net:  "tcp",
							Type: "none",
							V:    "2",
						}
						mutex.Lock()
						lines[cntForLine] = s.ExportToURL()
						mutex.Unlock()
					case protocol.ProtocolVMessTlsGrpc:
						//log.Trace("vmess+tls+grpc")
						sni, _ := common.HostToSNI(hosts[0], config.GetConfig().Host)
						s := sharing_link.V2RayN{
							Ps:   NameToShow(svrForLine, showQuota, noQuota),
							Add:  hostForLine,
							Port: strconv.Itoa(svrForLine.Port),
							ID:   arg.Password,
							Aid:  "0",
							Net:  "grpc",
							TLS:  "tls",
							Type: "none",
							Sni:  sni,
							Host: sni,
							Path: common.SimplyGetParam(arg.Method, "serviceName"),
							V:    "2",
						}
						mutex.Lock()
						lines[cntForLine] = s.ExportToURL()
						mutex.Unlock()
					case protocol.ProtocolJuicity:
						s := sharing_link.Juicity{
							Name:                  NameToShow(svrForLine, showQuota, noQuota),
							Server:                hostForLine,
							Port:                  svrForLine.Port,
							User:                  arg.Username,
							Password:              arg.Password,
							Sni:                   server.JuicityDomain,
							AllowInsecure:         false,
							CongestionControl:     "bbr",
							PinnedCertchainSha256: common.SimplyGetParam(svrForLine.Argument.Method, "pinned_certchain_sha256"),
							Protocol:              "juicity",
						}
						mutex.Lock()
						lines[cntForLine] = s.ExportToURL()
						mutex.Unlock()
					case model.ProtocolAnyTLS:
						sni, err := registrationTLSName(arg, hostForLine)
						if err != nil {
							log.Warn("anytls sni: %v", err)
							return
						}
						s := sharing_link.AnyTLS{
							Name:     NameToShow(svrForLine, showQuota, noQuota),
							Server:   hostForLine,
							Port:     svrForLine.Port,
							Password: arg.Password,
							Sni:      sni,
							Insecure: anyTLSInsecure(arg.Method),
						}
						mutex.Lock()
						lines[cntForLine] = s.ExportToURL()
						mutex.Unlock()
					default:
						log.Warn("unexpected protocol: %v", arg.Protocol)
					}
				})
				cnt++
			}
		}
	}

	if (typeMask & 2) == 2 {
		for i, relay := range relays {
			for j, svr := range svrs {
				if svr.NoRelay {
					continue
				}
				arg := model.GetRelayUserArgument(svr.Ticket, relay.Ticket, ticket, relay.Argument)
				hosts := strings.Split(relay.Hosts, ",")
				for _, host := range hosts {
					cntForLine := cnt
					hostForLine := host
					relayForLine := &relays[i]
					svrForLine := &svrs[j]
					runSubscriptionTask(func() {
						// it costs time
						if !ValidNetworkContext(ctx, hostForLine, v4v6Mask) {
							return
						}
						switch arg.Protocol {
						case protocol.ProtocolShadowsocks:
							s := sharing_link.SIP002{
								Name:     fmt.Sprintf("%v -> %v", NameToShow(relayForLine, showQuota, noQuota), NameToShow(svrForLine, showQuota, noQuota)),
								Server:   hostForLine,
								Port:     relayForLine.Port,
								Password: arg.Password,
								Cipher:   arg.Method,
								Plugin:   sharing_link.SIP003{},
							}
							mutex.Lock()
							lines[cntForLine] = s.ExportToURL()
							mutex.Unlock()
						case protocol.ProtocolVMessTCP:
							s := sharing_link.V2RayN{
								Ps:   fmt.Sprintf("%v -> %v", NameToShow(relayForLine, showQuota, noQuota), NameToShow(svrForLine, showQuota, noQuota)),
								Add:  hostForLine,
								Port: strconv.Itoa(relayForLine.Port),
								ID:   arg.Password,
								Aid:  "0",
								Net:  "tcp",
								Type: "none",
								V:    "2",
							}
							mutex.Lock()
							lines[cntForLine] = s.ExportToURL()
							mutex.Unlock()
						case protocol.ProtocolVMessTlsGrpc:
							//log.Trace("vmess+tls+grpc")
							sni, _ := common.HostToSNI(hosts[0], config.GetConfig().Host)
							s := sharing_link.V2RayN{
								Ps:   fmt.Sprintf("%v -> %v", NameToShow(relayForLine, showQuota, noQuota), NameToShow(svrForLine, showQuota, noQuota)),
								Add:  hostForLine,
								Port: strconv.Itoa(relayForLine.Port),
								ID:   arg.Password,
								Aid:  "0",
								Net:  "grpc",
								TLS:  "tls",
								Type: "none",
								Sni:  sni,
								Host: sni,
								Path: common.SimplyGetParam(arg.Method, "serviceName"),
								V:    "2",
							}
							mutex.Lock()
							lines[cntForLine] = s.ExportToURL()
							mutex.Unlock()
						case protocol.ProtocolJuicity:
							s := sharing_link.Juicity{
								Name:                  fmt.Sprintf("%v -> %v", NameToShow(relayForLine, showQuota, noQuota), NameToShow(svrForLine, showQuota, noQuota)),
								Server:                hostForLine,
								Port:                  relayForLine.Port,
								User:                  arg.Username,
								Password:              arg.Password,
								Sni:                   server.JuicityDomain,
								AllowInsecure:         false,
								CongestionControl:     "bbr",
								PinnedCertchainSha256: common.SimplyGetParam(relayForLine.Argument.Method, "pinned_certchain_sha256"),
								Protocol:              "juicity",
							}
							mutex.Lock()
							lines[cntForLine] = s.ExportToURL()
							mutex.Unlock()
						case model.ProtocolAnyTLS:
							sni, err := registrationTLSName(arg, hostForLine)
							if err != nil {
								log.Warn("anytls sni: %v", err)
								return
							}
							s := sharing_link.AnyTLS{
								Name:     fmt.Sprintf("%v -> %v", NameToShow(relayForLine, showQuota, noQuota), NameToShow(svrForLine, showQuota, noQuota)),
								Server:   hostForLine,
								Port:     relayForLine.Port,
								Password: arg.Password,
								Sni:      sni,
								Insecure: anyTLSInsecure(arg.Method),
							}
							mutex.Lock()
							lines[cntForLine] = s.ExportToURL()
							mutex.Unlock()
						default:
							log.Warn("unexpected protocol: %v", arg.Protocol)
						}
					})
					cnt++
				}
			}
		}
	}
	wg.Wait()
	// remove empty lines
	var i int
	for j := 0; j < len(lines); j++ {
		if lines[j] == "" {
			continue
		}
		if i != j {
			lines[i] = lines[j]
		}
		i++
	}
	lines = lines[:i]
	c.String(http.StatusOK, base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n"))))
}

func ValidNetwork(server string, v4v6Mask uint8) (ok bool) {
	return ValidNetworkContext(context.Background(), server, v4v6Mask)
}

func ValidNetworkContext(ctx context.Context, server string, v4v6Mask uint8) (ok bool) {
	return ServerNetTypeContext(ctx, server)&v4v6Mask > 0
}

func ServerNetType(server string) (typ uint8) {
	return ServerNetTypeContext(context.Background(), server)
}

func ServerNetTypeContext(ctx context.Context, server string) (typ uint8) {
	if ip, err := netip.ParseAddr(server); err != nil {
		addrs, err := lookupSubscriptionHost(ctx, server)
		if err != nil {
			// cannot resolve
			return 1 | 2
		}
		for _, a := range addrs {
			if net.ParseIP(a).To4() != nil {
				typ |= 1
			} else {
				typ |= 2
			}
		}
	} else if ip.IsLoopback() {
		typ = 1 | 2
	} else if ip.Is4() {
		typ = 1
	} else {
		typ = 2
	}
	return typ
}

func anyTLSInsecure(method string) *bool {
	switch common.SimplyGetParam(method, "insecure") {
	case "1":
		insecure := true
		return &insecure
	case "0":
		insecure := false
		return &insecure
	default:
		return nil
	}
}

func ResponseError(c *gin.Context, err error) {
	c.JSON(http.StatusOK, sharing_link.SIP008{
		Version: 1,
		Servers: []sharing_link.SIP008Server{{
			Remarks:    fmt.Sprintf("ERROR: %v", err),
			Server:     "127.0.0.1",
			ServerPort: 1024,
			Password:   PasswordReserve,
			Method:     "chacha20-ietf-poly1305",
			Plugin:     "",
			PluginOpts: "",
		}},
	})
}
