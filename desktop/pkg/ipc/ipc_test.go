package ipc

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestIPCServerClientAuthAndEvents(t *testing.T) {
	srv, err := NewServer("1.2.2", "deadbeef", 12345)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer srv.Stop()

	srv.Handle("echo", func(params json.RawMessage) (interface{}, error) {
		var in map[string]string
		_ = json.Unmarshal(params, &in)
		return map[string]string{"got": in["msg"]}, nil
	})
	srv.Start()

	lockPath := filepath.Join(t.TempDir(), "ipc.json")
	if err := WriteEndpointFile(lockPath, srv.Info()); err != nil {
		t.Fatalf("WriteEndpointFile failed: %v", err)
	}
	loaded, err := ReadEndpointFile(lockPath)
	if err != nil {
		t.Fatalf("ReadEndpointFile failed: %v", err)
	}

	// Reject wrong token
	badInfo := loaded
	badInfo.Token = "wrong-token"
	if _, _, err := Dial(badInfo, true, nil); err == nil {
		t.Fatal("expected Dial with invalid token to fail")
	}

	eventCh := make(chan string, 1)
	cli, authInfo, err := Dial(loaded, true, func(event string, data json.RawMessage) {
		if event == "hello-event" {
			eventCh <- string(data)
		}
	})
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer cli.Close()

	if authInfo.Version != "1.2.2" || authInfo.BinaryHash != "deadbeef" {
		t.Fatalf("unexpected authInfo: %+v", authInfo)
	}

	var out map[string]string
	if err := cli.Call("echo", map[string]string{"msg": "ping"}, &out); err != nil {
		t.Fatalf("Call(echo) failed: %v", err)
	}
	if out["got"] != "ping" {
		t.Fatalf("expected got=ping, got %+v", out)
	}

	if got := srv.SubscriberCount(); got != 1 {
		t.Fatalf("expected SubscriberCount == 1, got %d", got)
	}

	srv.BroadcastEvent("hello-event", map[string]string{"peer": "PC2"})
	select {
	case payload := <-eventCh:
		if payload == "" {
			t.Fatal("expected non-empty event payload")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broadcast event")
	}
}
