package service

import (
	"context"
	"fmt"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/common"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/log"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/nameserver"
	jsoniter "github.com/json-iterator/go"
	bolt "go.etcd.io/bbolt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const removeRecordsTimeout = 20 * time.Second

var dnsMu sync.Mutex

func GetServerByTicket(tx *bolt.Tx, ticket string) (server model.Server, err error) {
	f := func(tx *bolt.Tx) error {
		bkt := tx.Bucket([]byte(model.BucketServer))
		if bkt == nil {
			return bolt.ErrBucketNotFound
		}
		b := bkt.Get([]byte(ticket))
		if b == nil {
			return fmt.Errorf("%w: the server may not be registered", db.ErrKeyNotFound)
		}
		return jsoniter.Unmarshal(b, &server)
	}
	if tx != nil {
		if err = f(tx); err != nil {
			return model.Server{}, fmt.Errorf("GetServerByTicket: %w", err)
		}
		return server, nil
	}
	if err := db.DB().View(f); err != nil {
		return model.Server{}, fmt.Errorf("GetServerByTicket: %w", err)
	}
	return server, nil
}

func GetServersByChatIdentifier(tx *bolt.Tx, chatIdentifier string, includeRelay bool) (servers []model.Server, err error) {
	f := func(tx *bolt.Tx) error {
		bkt := tx.Bucket([]byte(model.BucketTicket))
		if bkt == nil {
			return nil
		}
		serverBkt := tx.Bucket([]byte(model.BucketServer))
		if serverBkt == nil {
			return nil
		}
		// get servers
		bkt.ForEach(func(k, v []byte) error {
			var tic model.Ticket
			if err := jsoniter.Unmarshal(v, &tic); err != nil {
				return nil
			}
			if tic.ChatIdentifier != chatIdentifier ||
				common.Expired(tic.ExpireAt) {
				return nil
			}
			switch tic.Type {
			case model.TicketTypeServer, model.TicketTypeRelay:
				if tic.Type == model.TicketTypeRelay && !includeRelay {
					return nil
				}
			default:
				return nil
			}
			var svr model.Server
			bServer := serverBkt.Get([]byte(tic.Ticket))
			if err := jsoniter.Unmarshal(bServer, &svr); err != nil {
				return nil
			}
			servers = append(servers, svr)
			return nil
		})
		return nil
	}
	if tx != nil {
		f(tx)
		return servers, nil
	}
	db.DB().View(f)
	return servers, nil
}

func AssignSubDomain(ip netip.Addr) (err error) {
	conf := config.GetConfig()
	domain, _ := common.HostToSNI(ip.String(), strings.TrimSuffix(conf.Host, "."))
	dnsMu.Lock()
	defer dnsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ns, err := nameserver.NewNameserver(conf.NameserverName, conf.NameserverToken)
	if err != nil {
		return err
	}
	return ns.Assign(ctx, domain, ip.String())
}

// RegisterServer save the server in db
func RegisterServer(wtx *bolt.Tx, server model.Server) (err error) {
	f := func(tx *bolt.Tx) error {
		ticObj, err := GetValidTicketObj(tx, server.Ticket)
		if err != nil {
			return err
		}
		if ticObj.Type != model.TicketTypeServer && ticObj.Type != model.TicketTypeRelay {
			return ErrInvalidTicket
		}
		bkt, err := tx.CreateBucketIfNotExists([]byte(model.BucketServer))
		if err != nil {
			return err
		}
		// register a new server
		var old model.Server
		var candidateDomain string
		if bOld := bkt.Get([]byte(server.Ticket)); bOld == nil {
			defer func() {
				if err == nil {
					log.Info("server %v launched. server arguments: %v", server.Argument)
					if err = AddFeedServer(tx, server, ServerActionLaunch); err != nil {
						log.Error("AddFeedServer:", err)
					}
				}
			}()
		} else {
			if err := jsoniter.Unmarshal(bOld, &old); err != nil {
				return err
			}
			if old.Argument.InfoHash() != server.Argument.InfoHash() {
				defer func() {
					if err == nil {
						log.Info("server %v info changed. from %v to %v", old.Argument, server.Argument)
						if err = AddFeedServer(tx, server, ServerActionServerInfoChanged); err != nil {
							log.Error("AddFeedServer:", err)
						}
					}
				}()
			}

			rootDomain := config.GetConfig().Host
			if oldManaged := serverManagedDomain(old, rootDomain); oldManaged != "" && oldManaged != serverManagedDomain(server, rootDomain) {
				candidateDomain = oldManaged
			}
		}
		if old.FailureCount >= model.MaxFailureCount {
			server.LastSeen = old.LastSeen
			log.Info("server %v reconnected. lastSeen: %v", server.Name, server.LastSeen.String())
			if err = AddFeedServer(tx, server, ServerActionReconnect); err != nil {
				log.Error("AddFeedServer:", err)
			}
		}
		old.BandwidthLimit.Update(server.BandwidthLimit)
		server.BandwidthLimit = old.BandwidthLimit

		server.FailureCount = 0
		server.LastSeen = time.Now()
		server.SyncNextSeen = false

		b, err := jsoniter.Marshal(server)
		if err != nil {
			return err
		}
		if err := bkt.Put([]byte(server.Ticket), b); err != nil {
			return err
		}
		if candidateDomain != "" {
			tx.OnCommit(func() { removeUnusedRecords([]string{candidateDomain}) })
		}
		return nil
	}
	if wtx != nil {
		if err := f(wtx); err != nil {
			return fmt.Errorf("RegisterServer: %w", err)
		}
		return nil
	}

	if err := db.DB().Update(f); err != nil {
		return fmt.Errorf("RegisterServer: %w", err)
	}
	return nil
}

func serverManagedDomain(server model.Server, rootDomain string) string {
	rootDomain = strings.TrimSuffix(rootDomain, ".")
	if rootDomain == "" || !model.ProtocolWithTLS(server.Argument.Protocol) {
		return ""
	}
	if server.Argument.Protocol == model.ProtocolAnyTLS && common.SimplyGetParam(server.Argument.Method, "sni") != "" {
		return ""
	}
	ip, err := netip.ParseAddr(model.GetFirstHost(server.Hosts))
	if err != nil || !ip.Is4() {
		return ""
	}
	domain, _ := common.HostToSNI(ip.String(), rootDomain)
	return domain
}

func filterUnusedDomains(svrBkt *bolt.Bucket, candidates []string, rootDomain string) []string {
	pending := make(map[string]struct{}, len(candidates))
	for _, domain := range candidates {
		pending[strings.ToLower(strings.TrimSuffix(domain, "."))] = struct{}{}
	}
	if svrBkt != nil && len(pending) != 0 {
		c := svrBkt.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var server model.Server
			if err := jsoniter.Unmarshal(v, &server); err != nil {
				log.Warn("check server DNS usage: %v", err)
				return nil
			}
			if domain := serverManagedDomain(server, rootDomain); domain != "" {
				delete(pending, strings.ToLower(domain))
			}
			for _, host := range model.GetHosts(server.Hosts) {
				delete(pending, strings.ToLower(strings.TrimSuffix(host, ".")))
			}
			if len(pending) == 0 {
				return nil
			}
		}
	}
	var unused []string
	for _, domain := range candidates {
		key := strings.ToLower(strings.TrimSuffix(domain, "."))
		if _, ok := pending[key]; ok {
			delete(pending, key)
			unused = append(unused, domain)
		}
	}
	return unused
}

// CleanInactiveServers removes inactive servers and their tickets, and removes servers without tickets.
func CleanInactiveServers(now time.Time, maxInactive time.Duration) (chatToSync []string, err error) {
	var candidateDomains []string
	if err := db.DB().Update(func(tx *bolt.Tx) error {
		svrBkt := tx.Bucket([]byte(model.BucketServer))
		if svrBkt == nil {
			return nil
		}
		ticBkt := tx.Bucket([]byte(model.BucketTicket))
		rootDomain := config.GetConfig().Host
		var serverKeysToDel, ticketKeysToDel [][]byte
		_ = svrBkt.ForEach(func(k, v []byte) error {
			var server model.Server
			if err := jsoniter.Unmarshal(v, &server); err != nil {
				log.Warn("clean server: %v", err)
				return nil
			}
			var ticket model.Ticket
			var hasTicket bool
			if ticBkt != nil {
				if b := ticBkt.Get(k); b != nil {
					if err := jsoniter.Unmarshal(b, &ticket); err != nil {
						log.Warn("clean ticket for server %v: %v", server.Name, err)
						return nil
					}
					hasTicket = true
				}
			}
			if now.Sub(server.LastSeen) < maxInactive && hasTicket {
				return nil
			}

			keyCopy := append([]byte(nil), k...)
			serverKeysToDel = append(serverKeysToDel, keyCopy)
			if hasTicket && (ticket.Type == model.TicketTypeServer || ticket.Type == model.TicketTypeRelay) {
				log.Info("remove server %v because of long time no see", server.Name)
				ticketKeysToDel = append(ticketKeysToDel, keyCopy)
				if ticket.ChatIdentifier != "" {
					chatToSync = append(chatToSync, ticket.ChatIdentifier)
				}
			} else if !hasTicket {
				log.Info("remove orphaned server %v without ticket", server.Name)
			}
			if domain := serverManagedDomain(server, rootDomain); domain != "" {
				candidateDomains = append(candidateDomains, domain)
			}
			return nil
		})
		if len(serverKeysToDel) == 0 {
			return nil
		}
		for _, key := range serverKeysToDel {
			if err := svrBkt.Delete(key); err != nil {
				return err
			}
		}
		for _, key := range ticketKeysToDel {
			if err := ticBkt.Delete(key); err != nil {
				return err
			}
		}
		if len(chatToSync) > 1 {
			chatToSync = common.Deduplicate(chatToSync)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	removeUnusedRecords(candidateDomains)
	return chatToSync, nil
}

func removeUnusedRecords(candidates []string) {
	if len(candidates) == 0 {
		return
	}
	conf := config.GetConfig()
	if conf.NameserverName == "" || conf.NameserverToken == "" {
		return
	}
	dnsMu.Lock()
	defer dnsMu.Unlock()
	// shortcut: only registrations committed before this check protect DNS, reserve names during provisioning to protect pending registrations.
	var domains []string
	if err := db.DB().View(func(tx *bolt.Tx) error {
		domains = filterUnusedDomains(tx.Bucket([]byte(model.BucketServer)), candidates, conf.Host)
		return nil
	}); err != nil {
		log.Warn("check server DNS usage: %v", err)
		return
	}
	if len(domains) == 0 {
		return
	}
	ns, err := nameserver.NewNameserver(conf.NameserverName, conf.NameserverToken)
	if err != nil {
		log.Warn("RemoveRecords: %v", err)
		return
	}
	for _, domain := range domains {
		ctx, cancel := context.WithTimeout(context.Background(), removeRecordsTimeout)
		if err = ns.RemoveRecords(ctx, domain); err != nil {
			log.Warn("RemoveRecords: %v", err)
		}
		cancel()
	}
}
