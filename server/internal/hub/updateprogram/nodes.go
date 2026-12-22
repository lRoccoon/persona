package updateprogram

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/update"
)

// NodeBuildName matches a personad build for one platform as bin/nodes holds it. Windows keeps .exe: dropping it
// would leave the downloaded program outside both manager lookup and update retention.
var NodeBuildName = lazyre.New(`^(?:personad|` + regexp.QuoteMeta(compat.DaemonBinary) + `)-[a-z0-9]+-[a-z0-9]+(?:\.exe)?$`)

// SetAsideOldNodes renames the personad builds in dir that would pass for the hub's own version and no longer are. The
// manager takes a personad there with no version file beside it for a build of the hub's version
// (internal/devices/packages.go), which stops being true once the hub updates itself without its nodes: Redeploy would
// put the old build back on every computer (#1825). Set aside as <name>.prev, the manager fetches the hub's own build
// from the release instead. A build with a version file says what it is and stays; the directory is never created. It
// returns the names it moved.
func SetAsideOldNodes(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var moved []string
	var first error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !NodeBuildName.MatchString(name) {
			continue
		}
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path + ".version"); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			first = errors.Join(first, err)
			continue
		}
		if tail, legacy := strings.CutPrefix(name, compat.DaemonBinary+"-"); legacy {
			f, err := os.Open(path)
			if err != nil {
				first = errors.Join(first, err)
				continue
			}
			owned := update.AliasMatchesPackage(f, "personad-"+tail)
			f.Close()
			if !owned {
				continue
			}
		}
		if err := os.Rename(path, path+".prev"); err != nil {
			first = errors.Join(first, err)
			continue
		}
		moved = append(moved, name)
	}
	return moved, first
}

// LabelUnstagedNodes preserves omitted backup platforms without advertising them
// as the restored Hub's version. Existing explicit version identities stay intact.
func LabelUnstagedNodes(dir, staged, from string) error {
	stagedEntries, err := os.ReadDir(staged)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, e := range stagedEntries {
		if e.Type().IsRegular() && NodeBuildName.MatchString(e.Name()) {
			present[e.Name()] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !NodeBuildName.MatchString(e.Name()) || present[e.Name()] {
			continue
		}
		marker := filepath.Join(dir, e.Name()+".version")
		if info, err := os.Lstat(marker); err == nil {
			if !info.Mode().IsRegular() {
				return errors.New("retained Node package has an invalid version marker")
			}
			version, err := os.ReadFile(marker)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(version)) == "" {
				return errors.New("retained Node package has an empty version marker")
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := writeRetainedNodeVersion(marker, from); err != nil {
			return err
		}
	}
	return nil
}

func writeRetainedNodeVersion(marker, version string) error {
	f, err := os.CreateTemp(filepath.Dir(marker), ".retained-node-version-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.WriteString(version + "\n"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Link atomically only when the destination is still absent.
	if err := os.Link(f.Name(), marker); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	d, err := os.Open(filepath.Dir(marker))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
