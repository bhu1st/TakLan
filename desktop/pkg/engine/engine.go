package engine

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"taklan/pkg/db"
	"taklan/pkg/filetransfer"
	"taklan/pkg/ipc"
	"taklan/pkg/network"
	"taklan/pkg/sysinfo"

	"github.com/google/uuid"
)

// IncomingAlertFunc is invoked when a remote peer sends a chat, ping, or file offer.
type IncomingAlertFunc func(eventType, senderHostname, senderNick string)

// EventFunc emits real-time UI events (matching Wails frontend event names).
type EventFunc func(eventName string, payload interface{})

// Engine manages LAN discovery, optional host server, client connection, SQLite history, and file streaming.
type Engine struct {
	database        *db.Database
	server          *network.Server
	client          *network.Client
	fileMgr         *filetransfer.Manager
	myPeer          network.Peer
	isHost          bool
	isConnected     bool
	isDiscovering   bool
	connectionError string
	serverAddr      string
	peers           []network.Peer
	connMu          sync.Mutex
	stateMu         sync.RWMutex
	stopMonitor     chan struct{}
	stopOnce        sync.Once
	onEvent         EventFunc
	onAlert         IncomingAlertFunc
}

// New creates a new headless Engine.
func New(database *db.Database, onEvent EventFunc, onAlert IncomingAlertFunc) *Engine {
	localIP := sysinfo.GetLocalIP()
	hostname := sysinfo.GetHostname()
	peerID := uuid.New().String()[:8]

	e := &Engine{
		database:      database,
		fileMgr:       filetransfer.NewManager(),
		peers:         make([]network.Peer, 0),
		stopMonitor:   make(chan struct{}),
		onEvent:       onEvent,
		onAlert:       onAlert,
		isDiscovering: true,
		myPeer: network.Peer{
			ID:       peerID,
			Nickname: hostname,
			IP:       localIP,
			Hostname: hostname,
			IsHost:   false,
			JoinedAt: time.Now().UnixMilli(),
		},
		serverAddr: fmt.Sprintf("%s:%d", localIP, network.TCPDefaultPort),
	}

	if e.database != nil {
		_ = e.database.UpsertPeer(hostname, peerID, hostname, localIP, false)
	}
	return e
}

// Start begins LAN discovery/election and starts the background network monitor.
func (e *Engine) Start() {
	go func() {
		e.discoverAndConnect()
		e.monitorNetwork()
	}()
}

// Stop shuts down monitoring, client/server networking, and the database.
func (e *Engine) Stop() {
	e.stopOnce.Do(func() {
		close(e.stopMonitor)
	})
	e.stopNetworkingLocked()
	if e.database != nil {
		_ = e.database.Close()
	}
}

func (e *Engine) emit(name string, payload interface{}) {
	if e.onEvent != nil {
		e.onEvent(name, payload)
	}
}

func (e *Engine) alert(eventType, senderHostname, senderNick string) {
	if e.onAlert != nil {
		e.onAlert(eventType, senderHostname, senderNick)
	}
}

func (e *Engine) getPriorityHostIPs() []string {
	if e.database == nil {
		return nil
	}
	knownPeers, err := e.database.GetKnownPeers()
	if err != nil {
		return nil
	}

	var hostIPs []string
	var otherIPs []string
	for _, kp := range knownPeers {
		if kp.IP == "" {
			continue
		}
		if kp.IsHost {
			hostIPs = append(hostIPs, kp.IP)
		} else {
			otherIPs = append(otherIPs, kp.IP)
		}
	}
	return append(hostIPs, otherIPs...)
}

func (e *Engine) emitStateUpdate() {
	state := e.GetState()
	e.emit("initial-state-updated", state)
	e.emit("peers-updated", state.Peers)
}

func (e *Engine) refreshLocalIP() string {
	localIP := sysinfo.GetLocalIP()
	e.stateMu.Lock()
	if localIP != "" && localIP != "127.0.0.1" {
		e.myPeer.IP = localIP
	} else if e.myPeer.IP == "" {
		e.myPeer.IP = "127.0.0.1"
	}
	current := e.myPeer.IP
	e.stateMu.Unlock()
	return current
}

func (e *Engine) stopNetworkingLocked() {
	e.stateMu.Lock()
	oldClient := e.client
	oldServer := e.server
	e.client = nil
	e.server = nil
	e.isConnected = false
	e.isHost = false
	e.myPeer.IsHost = false
	e.peers = nil
	e.stateMu.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}
	if oldServer != nil {
		oldServer.Stop()
	}
}

func (e *Engine) connectClientLocked(addr string, asHost bool) error {
	e.stateMu.Lock()
	oldClient := e.client
	e.client = nil
	e.isHost = asHost
	e.myPeer.IsHost = asHost
	e.serverAddr = addr
	e.isConnected = false
	e.connectionError = ""
	myPeerCopy := e.myPeer
	e.stateMu.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}

	var cli *network.Client
	cli = network.NewClient(addr, myPeerCopy, e.onPacketReceived, func(err error) {
		e.handleClientDisconnect(cli, err)
	})

	if err := cli.Connect(); err != nil {
		log.Printf("[Engine] Failed to connect TCP client to %s: %v", addr, err)
		e.stateMu.Lock()
		e.isConnected = false
		e.connectionError = fmt.Sprintf("Failed to connect to %s", addr)
		e.peers = nil
		e.stateMu.Unlock()
		return err
	}

	e.stateMu.Lock()
	e.client = cli
	e.isConnected = true
	e.connectionError = ""
	e.stateMu.Unlock()

	if e.database != nil {
		_ = e.database.UpsertPeer(myPeerCopy.Hostname, myPeerCopy.ID, myPeerCopy.Nickname, myPeerCopy.IP, asHost)
	}
	return nil
}

func (e *Engine) handleClientDisconnect(cli *network.Client, err error) {
	e.stateMu.Lock()
	if e.client != cli {
		e.stateMu.Unlock()
		return
	}
	e.client = nil
	e.isConnected = false
	if err != nil {
		e.connectionError = "Disconnected from host server"
	}
	e.peers = nil
	e.stateMu.Unlock()

	log.Printf("[Engine] Lost connection to host server: %v", err)
	e.emitStateUpdate()
}

func (e *Engine) discoverAndConnect() {
	e.connMu.Lock()
	defer e.connMu.Unlock()

	localIP := e.refreshLocalIP()

	e.stateMu.Lock()
	e.isDiscovering = true
	e.connectionError = ""
	e.stateMu.Unlock()
	e.emitStateUpdate()

	log.Printf("[Engine] Discovering active TakLan server on LAN...")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	discovered, err := network.DiscoverAny(ctx, network.TCPDefaultPort, e.getPriorityHostIPs())
	cancel()

	if err == nil && discovered.Addr != "" {
		log.Printf("[Engine] Discovered LAN server at %s (via %s)", discovered.Addr, discovered.Via)
		e.stopNetworkingLocked()
		_ = e.connectClientLocked(discovered.Addr, false)
	} else if network.CanBindPort(network.TCPDefaultPort) {
		log.Printf("[Engine] No active server found. Electing this node as Host Server!")
		e.stopNetworkingLocked()
		srv := network.NewServer(network.TCPDefaultPort, localIP)
		if startErr := srv.Start(); startErr != nil {
			log.Printf("[Engine] Failed to start server: %v", startErr)
			e.stateMu.Lock()
			e.isHost = false
			e.myPeer.IsHost = false
			e.isConnected = false
			e.connectionError = startErr.Error()
			e.stateMu.Unlock()
		} else {
			e.stateMu.Lock()
			e.server = srv
			e.stateMu.Unlock()
			hostAddr := fmt.Sprintf("%s:%d", localIP, network.TCPDefaultPort)
			_ = e.connectClientLocked(hostAddr, true)
		}
	} else {
		log.Printf("[Engine] Port %d in use locally. Joining local host server as Client.", network.TCPDefaultPort)
		e.stopNetworkingLocked()
		localAddr := fmt.Sprintf("127.0.0.1:%d", network.TCPDefaultPort)
		if connErr := e.connectClientLocked(localAddr, false); connErr != nil {
			_ = e.connectClientLocked(fmt.Sprintf("%s:%d", localIP, network.TCPDefaultPort), false)
		}
	}

	e.stateMu.Lock()
	e.isDiscovering = false
	e.stateMu.Unlock()
	e.emitStateUpdate()
}

func (e *Engine) monitorNetwork() {
	ticker := time.NewTicker(6 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-e.stopMonitor:
			return
		case <-ticker.C:
			e.stateMu.RLock()
			connected := e.isConnected
			discovering := e.isDiscovering
			isHost := e.isHost
			srv := e.server
			myIP := e.myPeer.IP
			e.stateMu.RUnlock()

			if discovering {
				continue
			}

			if !connected {
				e.discoverAndConnect()
				continue
			}

			if isHost && srv != nil && srv.ClientCount() <= 1 {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				discovered, err := network.DiscoverAny(ctx, network.TCPDefaultPort, e.getPriorityHostIPs())
				cancel()
				if err == nil && discovered.Addr != "" {
					if discovered.PeerCount > 1 || (myIP != "" && myIP > discovered.IP) {
						log.Printf("[Engine] Lonely host detected active LAN server at %s (peers=%d). Switching to Client.", discovered.Addr, discovered.PeerCount)
						e.connMu.Lock()
						e.stateMu.RLock()
						stillLonely := e.isHost && e.server != nil && e.server.ClientCount() <= 1
						e.stateMu.RUnlock()
						if stillLonely {
							e.refreshLocalIP()
							e.stopNetworkingLocked()
							_ = e.connectClientLocked(discovered.Addr, false)
							e.emitStateUpdate()
						}
						e.connMu.Unlock()
					}
				}
			}
		}
	}
}

// NormalizeHostInput validates and normalizes user-entered host IP[:port] strings.
func NormalizeHostInput(hostInput string) (string, error) {
	trimmed := strings.TrimSpace(hostInput)
	trimmed = strings.TrimPrefix(trimmed, "ws://")
	trimmed = strings.TrimPrefix(trimmed, "wss://")
	trimmed = strings.TrimPrefix(trimmed, "http://")
	trimmed = strings.TrimPrefix(trimmed, "https://")
	if idx := strings.Index(trimmed, "/"); idx != -1 {
		trimmed = trimmed[:idx]
	}
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return "", fmt.Errorf("host IP address cannot be empty")
	}

	if !strings.Contains(trimmed, ":") {
		return fmt.Sprintf("%s:%d", trimmed, network.TCPDefaultPort), nil
	}

	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil || strings.TrimSpace(host) == "" {
		return "", fmt.Errorf("invalid host address format (expected IP or IP:Port)")
	}
	if portStr == "" {
		portStr = strconv.Itoa(network.TCPDefaultPort)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("invalid TCP port: %s", portStr)
	}
	return fmt.Sprintf("%s:%d", strings.TrimSpace(host), port), nil
}

// ConnectToHost manually connects to a specific host IP[:port].
func (e *Engine) ConnectToHost(hostInput string) (ipc.StateSnapshot, error) {
	targetAddr, err := NormalizeHostInput(hostInput)
	if err != nil {
		return e.GetState(), err
	}

	hostOnly, _, _ := net.SplitHostPort(targetAddr)
	localSet := network.LocalIPSet(sysinfo.GetLocalInterfaces())

	e.stateMu.RLock()
	currentlyHosting := e.isHost && e.server != nil
	e.stateMu.RUnlock()

	if currentlyHosting && localSet[hostOnly] {
		return e.GetState(), fmt.Errorf("this computer is already hosting at %s", targetAddr)
	}

	probeCtx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	_, ok := network.ProbeHostAddr(probeCtx, targetAddr, 2*time.Second)
	cancel()
	if !ok {
		return e.GetState(), fmt.Errorf("could not reach TakLan host at %s — verify IP and host firewall port %d", targetAddr, network.TCPDefaultPort)
	}

	e.connMu.Lock()
	defer e.connMu.Unlock()

	e.refreshLocalIP()
	e.stopNetworkingLocked()
	if err := e.connectClientLocked(targetAddr, false); err != nil {
		e.emitStateUpdate()
		return e.GetState(), err
	}

	e.emitStateUpdate()
	return e.GetState(), nil
}

// RescanNetwork scans the LAN for an active host server and connects if found.
func (e *Engine) RescanNetwork() (ipc.StateSnapshot, error) {
	e.connMu.Lock()
	defer e.connMu.Unlock()

	e.refreshLocalIP()
	e.stateMu.Lock()
	e.isDiscovering = true
	e.connectionError = ""
	currentlyConnected := e.isConnected
	currentlyHost := e.isHost
	e.stateMu.Unlock()
	e.emitStateUpdate()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	discovered, err := network.DiscoverAny(ctx, network.TCPDefaultPort, e.getPriorityHostIPs())
	cancel()

	if err == nil && discovered.Addr != "" {
		log.Printf("[Engine] Rescan found LAN host at %s (via %s)", discovered.Addr, discovered.Via)
		e.stopNetworkingLocked()
		_ = e.connectClientLocked(discovered.Addr, false)
	} else if !currentlyConnected {
		localIP := e.refreshLocalIP()
		if !currentlyHost && network.CanBindPort(network.TCPDefaultPort) {
			e.stopNetworkingLocked()
			srv := network.NewServer(network.TCPDefaultPort, localIP)
			if startErr := srv.Start(); startErr != nil {
				e.stateMu.Lock()
				e.connectionError = startErr.Error()
				e.stateMu.Unlock()
			} else {
				e.stateMu.Lock()
				e.server = srv
				e.stateMu.Unlock()
				_ = e.connectClientLocked(fmt.Sprintf("%s:%d", localIP, network.TCPDefaultPort), true)
			}
		} else {
			e.stateMu.RLock()
			addr := e.serverAddr
			asHost := e.isHost
			e.stateMu.RUnlock()
			if addr != "" {
				_ = e.connectClientLocked(addr, asHost)
			}
		}
	}

	e.stateMu.Lock()
	e.isDiscovering = false
	e.stateMu.Unlock()
	e.emitStateUpdate()
	return e.GetState(), nil
}

func (e *Engine) getClient() *network.Client {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.client
}

func (e *Engine) sendPacket(packet network.Packet) error {
	cli := e.getClient()
	if cli == nil {
		return fmt.Errorf("not connected to host server")
	}
	return cli.SendPacket(packet)
}

func (e *Engine) getCombinedPeers() []ipc.CombinedPeer {
	e.stateMu.RLock()
	myHostname := e.myPeer.Hostname
	peersCopy := make([]network.Peer, len(e.peers))
	copy(peersCopy, e.peers)
	e.stateMu.RUnlock()

	var result []ipc.CombinedPeer
	onlineMap := make(map[string]bool)

	for _, p := range peersCopy {
		if p.Hostname == myHostname {
			continue
		}
		onlineMap[p.Hostname] = true
		result = append(result, ipc.CombinedPeer{
			ID:       p.ID,
			Nickname: p.Nickname,
			IP:       p.IP,
			Hostname: p.Hostname,
			IsHost:   p.IsHost,
			JoinedAt: p.JoinedAt,
			IsOnline: true,
		})
	}

	if e.database != nil {
		knownPeers, err := e.database.GetKnownPeers()
		if err == nil {
			for _, kp := range knownPeers {
				if kp.Hostname == myHostname {
					continue
				}
				if !onlineMap[kp.Hostname] {
					result = append(result, ipc.CombinedPeer{
						ID:       kp.ID,
						Nickname: kp.Nickname,
						IP:       kp.IP,
						Hostname: kp.Hostname,
						IsHost:   kp.IsHost,
						JoinedAt: kp.LastSeen,
						IsOnline: false,
					})
				}
			}
		}
	}

	return result
}

func (e *Engine) resolvePeerHostname(peerID string) string {
	if peerID == "" {
		return ""
	}
	e.stateMu.RLock()
	myID := e.myPeer.ID
	myHostname := e.myPeer.Hostname
	peersCopy := make([]network.Peer, len(e.peers))
	copy(peersCopy, e.peers)
	e.stateMu.RUnlock()

	if peerID == myID || peerID == myHostname {
		return myHostname
	}
	for _, p := range peersCopy {
		if p.ID == peerID || p.Hostname == peerID {
			return p.Hostname
		}
	}
	if e.database != nil {
		knownPeers, err := e.database.GetKnownPeers()
		if err == nil {
			for _, kp := range knownPeers {
				if kp.ID == peerID || kp.Hostname == peerID {
					return kp.Hostname
				}
			}
		}
	}
	return peerID
}

func (e *Engine) onPacketReceived(packet network.Packet) {
	e.stateMu.RLock()
	myPeer := e.myPeer
	e.stateMu.RUnlock()

	switch packet.Type {
	case network.TypeJoinAck:
		var ack network.JoinAckPayload
		if err := network.UnmarshalPayload(packet.Payload, &ack); err == nil {
			e.stateMu.Lock()
			e.peers = ack.Peers
			e.stateMu.Unlock()

			if e.database != nil {
				for _, p := range ack.Peers {
					_ = e.database.UpsertPeer(p.Hostname, p.ID, p.Nickname, p.IP, p.IsHost)
				}
			}
			e.emit("joined-ack", ack)
			e.emit("peers-updated", e.getCombinedPeers())
		}

	case network.TypePeerList:
		var payload network.PeerListPayload
		if err := network.UnmarshalPayload(packet.Payload, &payload); err == nil {
			e.stateMu.Lock()
			e.peers = payload.Peers
			e.stateMu.Unlock()

			if e.database != nil {
				for _, p := range payload.Peers {
					_ = e.database.UpsertPeer(p.Hostname, p.ID, p.Nickname, p.IP, p.IsHost)
				}
			}
			e.emit("peers-updated", e.getCombinedPeers())
		}

	case network.TypeChat:
		var chat network.ChatMessagePayload
		if err := network.UnmarshalPayload(packet.Payload, &chat); err == nil {
			if chat.SenderHostname == "" {
				chat.SenderHostname = e.resolvePeerHostname(chat.SenderID)
			}
			if chat.TargetID != "" && chat.TargetHostname == "" {
				chat.TargetHostname = e.resolvePeerHostname(chat.TargetID)
			}

			var replyRecord *db.ChatReplyRecord
			if chat.ReplyTo != nil {
				replyRecord = &db.ChatReplyRecord{
					ID:         chat.ReplyTo.ID,
					SenderNick: chat.ReplyTo.SenderNick,
					Content:    chat.ReplyTo.Content,
				}
			}

			if e.database != nil {
				_ = e.database.SaveMessage(db.MessageRecord{
					ID:             chat.ID,
					SenderID:       chat.SenderID,
					SenderHostname: chat.SenderHostname,
					SenderNick:     chat.SenderNick,
					SenderIP:       chat.SenderIP,
					TargetHostname: chat.TargetHostname,
					Content:        chat.Content,
					Timestamp:      chat.Timestamp,
					ReplyTo:        replyRecord,
				})
			}

			e.emit("new-message", chat)
			if chat.SenderID != myPeer.ID && chat.SenderHostname != myPeer.Hostname {
				target := ""
				if chat.TargetHostname != "" {
					target = chat.SenderHostname
				}
				e.alert("chat", target, chat.SenderNick)
			}
		}

	case network.TypePing:
		var ping network.PingPayload
		if err := network.UnmarshalPayload(packet.Payload, &ping); err == nil {
			e.emit("ping-received", ping)
			if ping.SenderID != myPeer.ID {
				e.alert("ping", e.resolvePeerHostname(ping.SenderID), ping.SenderNick)
			}
		}

	case network.TypeFileOffer:
		var offer network.FileOfferPayload
		if err := network.UnmarshalPayload(packet.Payload, &offer); err == nil {
			if offer.SenderHostname == "" {
				offer.SenderHostname = e.resolvePeerHostname(offer.SenderID)
			}
			if offer.TargetID != "" && offer.TargetHostname == "" {
				offer.TargetHostname = e.resolvePeerHostname(offer.TargetID)
			}

			e.fileMgr.RegisterIncomingOffer(offer.TransferID, offer.SenderID, offer.SenderNick, offer.TargetID, offer.FileName, offer.FileSize)
			if e.database != nil {
				_ = e.database.SaveFileOffer(db.FileOfferRecord{
					TransferID:     offer.TransferID,
					SenderID:       offer.SenderID,
					SenderHostname: offer.SenderHostname,
					SenderNick:     offer.SenderNick,
					SenderIP:       offer.SenderIP,
					TargetHostname: offer.TargetHostname,
					FileName:       offer.FileName,
					FileSize:       offer.FileSize,
					Status:         "offered",
					SavePath:       "",
					Timestamp:      offer.Timestamp,
				})
			}

			e.emit("file-offer", offer)
			if offer.SenderID != myPeer.ID && offer.SenderHostname != myPeer.Hostname {
				target := ""
				if offer.TargetHostname != "" {
					target = offer.SenderHostname
				}
				e.alert("file-offer", target, offer.SenderNick)
			}
		}

	case network.TypeFileResponse:
		var resp network.FileResponsePayload
		if err := network.UnmarshalPayload(packet.Payload, &resp); err == nil {
			statusStr := "rejected"
			if resp.Accepted {
				statusStr = "transferring"
			}
			if e.database != nil {
				if resp.RecipientID == myPeer.ID {
					_ = e.database.UpdateFileStatus(resp.TransferID, statusStr, resp.SavePath)
				} else {
					_ = e.database.UpdateFileStatus(resp.TransferID, statusStr, "")
				}
			}

			if resp.RecipientID != myPeer.ID {
				resp.SavePath = ""
			}

			e.emit("file-response", resp)
			if resp.Accepted && resp.RecipientID != myPeer.ID {
				go e.fileMgr.StartSendingStream(resp.TransferID, func(chunkIndex, totalChunks int, dataB64 string) error {
					chunkPayload, _ := network.MarshalPayload(network.FileChunkPayload{
						TransferID:  resp.TransferID,
						ChunkIndex:  chunkIndex,
						TotalChunks: totalChunks,
						DataB64:     dataB64,
					})
					return e.sendPacket(network.Packet{Type: network.TypeFileChunk, Payload: chunkPayload})
				}, func(status string, progress float64, errStr string) {
					statusPayload, _ := network.MarshalPayload(network.FileStatusPayload{
						TransferID: resp.TransferID,
						Status:     status,
						Progress:   progress,
						Error:      errStr,
					})
					if e.database != nil {
						_ = e.database.UpdateFileStatus(resp.TransferID, status, "")
					}
					_ = e.sendPacket(network.Packet{Type: network.TypeFileStatus, Payload: statusPayload})
				})
			}
		}

	case network.TypeFileChunk:
		var chunk network.FileChunkPayload
		if err := network.UnmarshalPayload(packet.Payload, &chunk); err == nil {
			progress, isComplete, err := e.fileMgr.WriteChunk(chunk.TransferID, chunk.ChunkIndex, chunk.TotalChunks, chunk.DataB64)
			statusStr := "transferring"
			errStr := ""
			if err != nil {
				statusStr = "failed"
				errStr = err.Error()
			} else if isComplete {
				statusStr = "completed"
			}

			savePath := ""
			if t := e.fileMgr.GetTransfer(chunk.TransferID); t != nil {
				savePath = t.SavePath
			}

			if e.database != nil {
				_ = e.database.UpdateFileStatus(chunk.TransferID, statusStr, savePath)
			}

			statusPayload := network.FileStatusPayload{
				TransferID: chunk.TransferID,
				Status:     statusStr,
				Progress:   progress,
				SavePath:   savePath,
				Error:      errStr,
			}
			e.emit("file-progress", statusPayload)
		}

	case network.TypeFileStatus:
		var status network.FileStatusPayload
		if err := network.UnmarshalPayload(packet.Payload, &status); err == nil {
			if e.database != nil {
				_ = e.database.UpdateFileStatus(status.TransferID, status.Status, "")
			}
			e.emit("file-progress", status)
		}
	}
}

// GetState returns the current node connection state and combined peer directory.
func (e *Engine) GetState() ipc.StateSnapshot {
	e.stateMu.RLock()
	myPeer := e.myPeer
	isHost := e.isHost
	isConnected := e.isConnected
	isDiscovering := e.isDiscovering
	connectionError := e.connectionError
	serverAddr := e.serverAddr
	e.stateMu.RUnlock()

	return ipc.StateSnapshot{
		MyPeer:          myPeer,
		IsHost:          isHost,
		IsConnected:     isConnected,
		IsDiscovering:   isDiscovering,
		ConnectionError: connectionError,
		ServerAddr:      serverAddr,
		Peers:           e.getCombinedPeers(),
	}
}

// GetMessageHistory returns paginated message history from SQLite.
func (e *Engine) GetMessageHistory(targetHostname, targetID string, beforeTimestamp int64, limit int) ([]db.MessageRecord, error) {
	if e.database == nil {
		return []db.MessageRecord{}, nil
	}
	e.stateMu.RLock()
	myHostname := e.myPeer.Hostname
	myID := e.myPeer.ID
	e.stateMu.RUnlock()
	return e.database.GetMessages(targetHostname, targetID, myHostname, myID, beforeTimestamp, limit)
}

// GetFileOffersHistory returns paginated file offer history from SQLite.
func (e *Engine) GetFileOffersHistory(targetHostname, targetID string, beforeTimestamp int64, limit int) ([]db.FileOfferRecord, error) {
	if e.database == nil {
		return []db.FileOfferRecord{}, nil
	}
	e.stateMu.RLock()
	myHostname := e.myPeer.Hostname
	myID := e.myPeer.ID
	e.stateMu.RUnlock()
	return e.database.GetFileOffers(targetHostname, targetID, myHostname, myID, beforeTimestamp, limit)
}

// SetNickname updates the peer's nickname locally and on the LAN.
func (e *Engine) SetNickname(newNick string) (bool, error) {
	if newNick == "" {
		return false, fmt.Errorf("nickname cannot be empty")
	}
	e.stateMu.Lock()
	e.myPeer.Nickname = newNick
	myPeer := e.myPeer
	cli := e.client
	e.stateMu.Unlock()

	if e.database != nil {
		_ = e.database.UpsertPeer(myPeer.Hostname, myPeer.ID, myPeer.Nickname, myPeer.IP, myPeer.IsHost)
	}
	if cli != nil {
		if err := cli.UpdateNickname(newNick); err != nil {
			return false, err
		}
	}
	return true, nil
}

// SendChatMessage persists and broadcasts/routes a chat message.
func (e *Engine) SendChatMessage(targetID, targetHostname, content, replyToID, replyToNick, replyToContent string) error {
	msgID := uuid.New().String()[:8]
	now := network.CurrentTimestamp()

	if targetHostname == "" && targetID != "" {
		targetHostname = e.resolvePeerHostname(targetID)
	}

	var replyPayload *network.ChatReplyPayload
	var replyRecord *db.ChatReplyRecord
	if replyToID != "" {
		replyPayload = &network.ChatReplyPayload{
			ID:         replyToID,
			SenderNick: replyToNick,
			Content:    replyToContent,
		}
		replyRecord = &db.ChatReplyRecord{
			ID:         replyToID,
			SenderNick: replyToNick,
			Content:    replyToContent,
		}
	}

	e.stateMu.RLock()
	myPeer := e.myPeer
	cli := e.client
	e.stateMu.RUnlock()

	msgPayload := network.ChatMessagePayload{
		ID:             msgID,
		SenderID:       myPeer.ID,
		SenderHostname: myPeer.Hostname,
		SenderNick:     myPeer.Nickname,
		SenderIP:       myPeer.IP,
		TargetID:       targetID,
		TargetHostname: targetHostname,
		Content:        content,
		Timestamp:      now,
		ReplyTo:        replyPayload,
	}

	if e.database != nil {
		_ = e.database.SaveMessage(db.MessageRecord{
			ID:             msgID,
			SenderID:       myPeer.ID,
			SenderHostname: myPeer.Hostname,
			SenderNick:     myPeer.Nickname,
			SenderIP:       myPeer.IP,
			TargetHostname: targetHostname,
			Content:        content,
			Timestamp:      now,
			ReplyTo:        replyRecord,
		})
	}

	e.emit("new-message", msgPayload)

	if cli != nil {
		return cli.SendChatMessage(msgID, targetID, targetHostname, content, replyPayload)
	}
	return nil
}

// SendPing sends a buzz alert to targetID (or all peers if empty).
func (e *Engine) SendPing(targetID string) error {
	cli := e.getClient()
	if cli == nil {
		return fmt.Errorf("client not connected")
	}
	return cli.SendPing(targetID)
}

// SendFileOffer registers a local file and sends a FILE_OFFER packet.
func (e *Engine) SendFileOffer(targetID, filePath string) (string, error) {
	cli := e.getClient()
	if cli == nil {
		return "", fmt.Errorf("client not connected")
	}
	if filePath == "" {
		return "", fmt.Errorf("file path is empty")
	}

	e.stateMu.RLock()
	myPeer := e.myPeer
	e.stateMu.RUnlock()

	transferID := uuid.New().String()[:8]
	state, err := e.fileMgr.RegisterOffer(transferID, myPeer.ID, myPeer.Nickname, targetID, filePath)
	if err != nil {
		return "", err
	}

	targetHost := e.resolvePeerHostname(targetID)
	now := network.CurrentTimestamp()

	offer := network.FileOfferPayload{
		TransferID:     transferID,
		SenderID:       myPeer.ID,
		SenderHostname: myPeer.Hostname,
		SenderNick:     myPeer.Nickname,
		SenderIP:       myPeer.IP,
		TargetID:       targetID,
		TargetHostname: targetHost,
		FileName:       state.FileName,
		FileSize:       state.FileSize,
		Timestamp:      now,
	}
	offerPayload, _ := network.MarshalPayload(offer)

	if e.database != nil {
		_ = e.database.SaveFileOffer(db.FileOfferRecord{
			TransferID:     transferID,
			SenderID:       myPeer.ID,
			SenderHostname: myPeer.Hostname,
			SenderNick:     myPeer.Nickname,
			SenderIP:       myPeer.IP,
			TargetHostname: targetHost,
			FileName:       state.FileName,
			FileSize:       state.FileSize,
			Status:         "offered",
			SavePath:       filePath,
			Timestamp:      now,
		})
	}

	if err := cli.SendPacket(network.Packet{Type: network.TypeFileOffer, Payload: offerPayload}); err != nil {
		return "", err
	}

	e.emit("file-offer", offer)
	return transferID, nil
}

// GetFileOfferSummary returns metadata needed by the UI save dialog for a transfer.
func (e *Engine) GetFileOfferSummary(transferID string) (ipc.FileOfferSummary, error) {
	t := e.fileMgr.GetTransfer(transferID)
	if t == nil {
		return ipc.FileOfferSummary{}, fmt.Errorf("transfer offer not found")
	}
	return ipc.FileOfferSummary{
		TransferID: t.TransferID,
		FileName:   t.FileName,
		SenderNick: t.SenderNick,
	}, nil
}

// AcceptFileTransfer opens the save target and notifies the sender to begin streaming chunks.
func (e *Engine) AcceptFileTransfer(transferID, savePath string) error {
	if savePath == "" {
		return e.RejectFileTransfer(transferID)
	}

	if _, err := e.fileMgr.AcceptTransfer(transferID, savePath); err != nil {
		return err
	}

	if e.database != nil {
		_ = e.database.UpdateFileStatus(transferID, "transferring", savePath)
	}

	e.emit("file-progress", network.FileStatusPayload{
		TransferID: transferID,
		Status:     "transferring",
		Progress:   0,
		SavePath:   savePath,
	})

	e.stateMu.RLock()
	myID := e.myPeer.ID
	e.stateMu.RUnlock()

	respPayload, _ := network.MarshalPayload(network.FileResponsePayload{
		TransferID:  transferID,
		RecipientID: myID,
		Accepted:    true,
		SavePath:    savePath,
	})
	return e.sendPacket(network.Packet{Type: network.TypeFileResponse, Payload: respPayload})
}

// RejectFileTransfer declines an incoming file transfer.
func (e *Engine) RejectFileTransfer(transferID string) error {
	if e.database != nil {
		_ = e.database.UpdateFileStatus(transferID, "rejected", "")
	}
	e.stateMu.RLock()
	myID := e.myPeer.ID
	e.stateMu.RUnlock()

	respPayload, _ := network.MarshalPayload(network.FileResponsePayload{
		TransferID:  transferID,
		RecipientID: myID,
		Accepted:    false,
	})
	return e.sendPacket(network.Packet{Type: network.TypeFileResponse, Payload: respPayload})
}
