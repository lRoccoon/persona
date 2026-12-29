package kbtools

import "testing"

type localPrimaryFake struct{ local bool }

func (f localPrimaryFake) LocalPrimaryMemory() bool { return f.local }

func TestLocalPrimaryMemoryPredicates(t *testing.T) {
	if LocalPrimaryMemory(nil) {
		t.Fatal("nil owner reported local primary")
	}
	if LocalPrimaryMemory(localPrimaryFake{local: false}) {
		t.Fatal("remote engine reported local")
	}
	if !LocalPrimaryMemory(localPrimaryFake{local: true}) {
		t.Fatal("loopback engine not detected")
	}
}

func TestLeaderRecallAllowedByTopicAndLocalEngine(t *testing.T) {
	cases := []struct {
		name       string
		topicEmpty bool
		local      bool
		want       bool
	}{
		{"empty topic allowed remotely", true, false, true},
		{"sensitive history remote stays closed", false, false, false},
		{"sensitive history loopback allowed", false, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LeaderRecallAllowed(tc.topicEmpty, tc.local); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
