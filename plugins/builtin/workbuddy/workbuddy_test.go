package workbuddy

import "testing"

func TestWorkBuddyManifest(t *testing.T) {
	m := New().Manifest()
	if m.ID != "workbuddy" || m.DisplayName != "WorkBuddy" {
		t.Fatalf("unexpected WorkBuddy identity: %+v", m)
	}
	if len(m.Protocols) != 1 || m.Protocols[0] != "workbuddy-native" {
		t.Fatalf("unexpected WorkBuddy protocols: %v", m.Protocols)
	}
	if len(m.AuthFlows) == 0 {
		t.Fatal("WorkBuddy must declare auth flows")
	}
}
