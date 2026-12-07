package localimage

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func put(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// A link inside the directory that leads out of it, to a directory or to a file, by an absolute or a relative target,
// does not read what is outside, named relative to the directory or by an absolute path under it: the path passes the
// check on its text, and os.Root is what refuses the link.
func TestReadRefusesLinksOut(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	pic := pngBytes(t)
	put(t, filepath.Join(root, "inside.png"), pic)
	secret := put(t, filepath.Join(base, "outside", "secret.png"), pic)
	link(t, filepath.Dir(secret), filepath.Join(root, "out"))
	link(t, filepath.Join("..", "outside"), filepath.Join(root, "up"))
	link(t, secret, filepath.Join(root, "secret.png"))
	link(t, filepath.Join("..", "outside", "secret.png"), filepath.Join(root, "relative.png"))
	for _, path := range []string{
		"out/secret.png", filepath.Join(root, "out", "secret.png"), "up/secret.png", filepath.Join(root, "up", "secret.png"),
		"secret.png", filepath.Join(root, "secret.png"), "relative.png", filepath.Join(root, "relative.png"),
	} {
		if _, data, code, err := Read(root, path); err == nil || code != "invalid_path" {
			t.Errorf("%s: %d bytes read, %s %v", path, len(data), code, err)
		}
	}
	if rel, data, _, err := Read(root, filepath.Join(root, "inside.png")); err != nil || rel != "inside.png" || !bytes.Equal(data, pic) {
		t.Errorf("inside.png: %q %d bytes, %v", rel, len(data), err)
	}
}

// A directory that is itself a link (a ~/.persona that is one) reads its files named through the link, under its real
// path, or relative to it.
func TestReadThroughALinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	pic := put(t, filepath.Join(real, "tmp-img", "shot.png"), pngBytes(t))
	alias := filepath.Join(base, "alias")
	link(t, real, alias)
	for _, path := range []string{filepath.Join(alias, "tmp-img", "shot.png"), pic, filepath.Join("tmp-img", "shot.png")} {
		if rel, data, _, err := Read(alias, path); err != nil || rel != filepath.Join("tmp-img", "shot.png") || len(data) == 0 {
			t.Errorf("%s: %q %d bytes, %v", path, rel, len(data), err)
		}
	}
}

// What is not a picture file of at most MaxBytes in the directory comes back with its code.
func TestReadRefusesWhatIsNotAPicture(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	pic := pngBytes(t)
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(base, "beside.png"), pic)
	for name, c := range map[string]struct{ path, code string }{
		"over MaxBytes":  {put(t, filepath.Join(root, "big.png"), append(pic, make([]byte, MaxBytes)...)), "too_large"},
		"empty":          {put(t, filepath.Join(root, "empty.png"), nil), "invalid_format"},
		"a directory":    {filepath.Join(root, "dir"), "invalid_path"},
		"not a picture":  {put(t, filepath.Join(root, "notes.png"), []byte("just some text, not a picture")), "invalid_format"},
		"missing":        {filepath.Join(root, "missing.png"), "read_failed"},
		"outside":        {filepath.Join(base, "beside.png"), "invalid_path"},
		"parent":         {filepath.Join("..", "beside.png"), "invalid_path"},
		"the directory":  {root, "invalid_path"},
		"no such root":   {filepath.Join(base, "none", "a.png"), "invalid_path"},
		"empty relative": {"", "invalid_path"},
	} {
		dir := root
		if name == "no such root" {
			dir = filepath.Join(base, "none")
		}
		if _, data, code, err := Read(dir, c.path); err == nil || code != c.code {
			t.Errorf("%s: %d bytes, %q %v, want %s", name, len(data), code, err, c.code)
		}
	}
}
