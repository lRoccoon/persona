package assistant

import "testing"

// TestProcessesForgetProcIdentity pins the W6-3a discard eviction: a proc is
// removed from the session index and every provisional key bound to it, while a
// same-id replacement and another proc's key survive.
func TestProcessesForgetProcIdentity(t *testing.T) {
	t.Run("current identity", func(t *testing.T) {
		d := &Processes[int]{}
		d.Register("s", "key", 1)
		if !d.ForgetProc("s", 1) {
			t.Fatal("ForgetProc must report the session index held the proc")
		}
		if d.Session("s") != 0 || d.Provisional("key") != 0 {
			t.Fatal("session and provisional key must both be gone")
		}
		if d.ForgetProc("s", 1) {
			t.Fatal("a second identity forget must report false")
		}
	})
	t.Run("same-id replacement survives", func(t *testing.T) {
		d := &Processes[int]{}
		d.Register("s", "key-old", 1)
		d.Register("s", "key-next", 2)
		d.Register("other", "key-other", 3)
		if d.ForgetProc("s", 1) {
			t.Fatal("session already names the replacement; forget must report false")
		}
		if d.Session("s") != 2 {
			t.Fatalf("same-id replacement lost: got %v", d.Session("s"))
		}
		if d.Provisional("key-old") != 0 {
			t.Fatal("old proc's provisional key leaked")
		}
		if d.Provisional("key-next") != 2 || d.Provisional("key-other") != 3 {
			t.Fatal("replacement and unrelated keys must survive")
		}
	})
}
