package ipc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"taklan/pkg/db"
	"taklan/pkg/network"
)

// EndpointInfo describes the active per-user agent IPC server.
type EndpointInfo struct {
	Addr       string `json:"addr"`
	Token      string `json:"token"`
	PID        int    `json:"pid"`
	Version    string `json:"version"`
	BinaryHash string `json:"binaryHash"`
}

// CombinedPeer mirrors the UI peer list item returned by the agent.
type CombinedPeer struct {
	ID       string `json:"id"`
	Nickname string `json:"nickname"`
	IP       string `json:"ip"`
	Hostname string `json:"hostname"`
	IsHost   bool   `json:"isHost"`
	JoinedAt int64  `json:"joinedAt"`
	IsOnline bool   `json:"isOnline"`
}

// StateSnapshot represents the full node state exposed to the desktop UI.
type StateSnapshot struct {
	MyPeer          network.Peer   `json:"myPeer"`
	IsHost          bool           `json:"isHost"`
	IsConnected     bool           `json:"isConnected"`
	IsDiscovering   bool           `json:"isDiscovering"`
	ConnectionError string         `json:"connectionError"`
	ServerAddr      string         `json:"serverAddr"`
	Peers           []CombinedPeer `json:"peers"`
}

// Envelope is a newline-delimited JSON frame sent over the local IPC socket.
type Envelope struct {
	Kind   string          `json:"kind"` // "req", "resp", "event"
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Token  string          `json:"token,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

type HistoryQuery struct {
	TargetHostname  string `json:"targetHostname"`
	TargetID        string `json:"targetId"`
	BeforeTimestamp int64  `json:"beforeTimestamp"`
	Limit           int    `json:"limit"`
}

type SendChatParams struct {
	TargetID       string `json:"targetId"`
	TargetHostname string `json:"targetHostname"`
	Content        string `json:"content"`
	ReplyToID      string `json:"replyToId"`
	ReplyToNick    string `json:"replyToNick"`
	ReplyToContent string `json:"replyToContent"`
}

type SendFileParams struct {
	TargetID string `json:"targetId"`
	FilePath string `json:"filePath"`
}

type AcceptFileParams struct {
	TransferID string `json:"transferId"`
	SavePath   string `json:"savePath"`
}

type FileOfferSummary struct {
	TransferID string `json:"transferId"`
	FileName   string `json:"fileName"`
	SenderNick string `json:"senderNick"`
}

type ShowWindowEvent struct {
	TargetHostname string `json:"targetHostname,omitempty"`
}

// Keep db import referenced cleanly for shared DTO assertions.
var _ = db.MessageRecord{}

// GenerateToken returns a random 32-byte hex authentication token.
func GenerateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// WriteEndpointFile atomically persists EndpointInfo to lockPath.
func WriteEndpointFile(lockPath string, info EndpointInfo) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := lockPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, lockPath)
}

// ReadEndpointFile loads EndpointInfo from lockPath.
func ReadEndpointFile(lockPath string) (EndpointInfo, error) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return EndpointInfo{}, err
	}
	var info EndpointInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return EndpointInfo{}, err
	}
	return info, nil
}
