package panes

// WriteCurrent has write write under the id that session id has now, and returns that id. A scan that names the real session
// of a placeholder meanwhile may have taken the record over without what was written, so it is written there too: whatever
// a scan's moment, the session has it. It is for marks and limits, which do not hurt under the placeholder: a record that
// names the pane must not stay there and is written in turn with the scan's move.
func WriteCurrent(id string, resolve func(id string) string, write func(id string)) string {
	now := resolve(id)
	write(now)
	if named := resolve(id); named != now {
		write(named)
		return named
	}
	return now
}
