package kb

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// replayArchiveDeltas applies newline-terminated JSON records of the baseline's generation in file order.
// A partial tail is uncommitted. An invalid complete record must surface as a read error.
func replayArchiveDeltas[T any](path string, gen uint64, apply func(T)) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var row struct {
			Gen     *uint64         `json:"gen"`
			Entries json.RawMessage `json:"entries"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		if row.Gen == nil {
			return fmt.Errorf("%s line %d: missing generation", path, n)
		}
		if *row.Gen != gen {
			continue
		}
		var entries T
		if err := json.Unmarshal(row.Entries, &entries); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		apply(entries)
	}
}

// replaceArchiveBaseline publishes the durable snapshot before removing the old delta file. The snapshot's new
// generation makes any surviving records harmless if the process stops between these operations.
func replaceArchiveBaseline(path, logPath string, raw []byte, write func(string, []byte) error) error {
	if err := write(path, raw); err != nil {
		return err
	}
	if err := os.Remove(logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
