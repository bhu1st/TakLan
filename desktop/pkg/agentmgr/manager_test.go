package agentmgr

import (
	"os"
	"path/filepath"
	"testing"

	"taklan/pkg/ipc"
)

func TestEnsureBinaryOnDiskIdempotentAndUpgrades(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "agent", "taklan-agent.exe")

	v1 := []byte("agent-binary-v1")
	changed, err := ensureBinaryOnDisk(target, v1)
	if err != nil {
		t.Fatalf("first install failed: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on initial install")
	}

	// Second call with identical bytes must be a no-op
	changed, err = ensureBinaryOnDisk(target, v1)
	if err != nil {
		t.Fatalf("idempotent install failed: %v", err)
	}
	if changed {
		t.Fatal("expected changed=false when binary hash already matches")
	}

	// Upgrading with different bytes replaces binary
	v2 := []byte("agent-binary-v2")
	changed, err = ensureBinaryOnDisk(target, v2)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on upgrade")
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(got) != string(v2) {
		t.Fatalf("expected %q, got %q", string(v2), string(got))
	}
}

func TestIsAgentUpToDate(t *testing.T) {
	running := &ipc.EndpointInfo{
		Version:    "1.2.2",
		BinaryHash: "abc123",
	}

	if !isAgentUpToDate("1.2.2", "abc123", "abc123", running) {
		t.Fatal("expected up-to-date when version and hashes match")
	}
	if isAgentUpToDate("1.2.3", "abc123", "abc123", running) {
		t.Fatal("expected mismatch when version differs")
	}
	if isAgentUpToDate("1.2.2", "def456", "def456", running) {
		t.Fatal("expected mismatch when running binary hash differs")
	}
	if isAgentUpToDate("1.2.2", "abc123", "other", running) {
		t.Fatal("expected mismatch when disk binary hash differs")
	}
	if isAgentUpToDate("1.2.2", "abc123", "abc123", nil) {
		t.Fatal("expected false when no running agent is present")
	}
}
