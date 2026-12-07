package channelimages

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// A file on the manager's own computer is a picture's other source (#14462), apart from the web addresses remoteimage
// fetches: a picture the assistant made in its working directory, named by its absolute path or one under "~/". It is
// read only for an owner's private answer whose conversation runs on a computer whose node the manager itself starts
// (a local computer), so the manager opens the very files the conversation wrote; the assistant's channels_images.go
// decides that and hands over the Root.

// Root is where an answer's pictures may be read on the manager's own computer: the assistant directory of the
// conversation's computer, and the home directory "~/" names there. The zero Root reads none, as for a conversation on
// another computer, whose files the manager reaches only through its node.
type Root struct{ dir, home string }

// NewRoot is the Root of the assistant directory dir, home naming "~/"; the zero Root when dir is "".
func NewRoot(dir, home string) Root {
	if dir == "" {
		return Root{}
	}
	return Root{dir: dir, home: home}
}

// Reads reports whether r reads pictures at all: it is not the zero Root.
func (r Root) Reads() bool { return r.dir != "" }

// IsDir reports whether path is r's directory, where a conversation that runs there writes its pictures: the same path,
// or the same directory once symbolic links are followed.
func (r Root) IsDir(path string) bool {
	if r.dir == "" || path == "" {
		return false
	}
	if filepath.Clean(path) == filepath.Clean(r.dir) {
		return true
	}
	a, errA := filepath.EvalSymlinks(path)
	b, errB := filepath.EvalSymlinks(r.dir)
	return errA == nil && errB == nil && a == b
}

// IsLocal reports whether address names a file on a computer rather than a web address: an absolute path or one under
// "~/". A relative path is neither, and is not sent.
func IsLocal(address string) bool { return filepath.IsAbs(address) || strings.HasPrefix(address, "~/") }

var (
	errNoRoot   = errors.New("no directory to read pictures from on this computer")
	errNoHome   = errors.New("the computer's home directory is not known")
	errRelative = errors.New("not an absolute path")
	errParent   = errors.New("the path has a '..' part")
	errType     = errors.New("not a PNG or JPEG")
	errNoCheck  = errors.New("nothing to check that it decodes")
	errTooLarge = fmt.Errorf("larger than %d bytes and not made smaller", channel.ImageMost)
)

// Read is the picture at path as a channel sends it. path is absolute or under "~/", with no ".." part, and names a
// file whose real path (links followed, so a ~/.persona or /var that is a link names it either way) is inside r's
// directory; it is opened there through os.Root (localimage.Read, which also refuses one over localimage.MaxBytes), so
// a link swapped in meanwhile does not lead out. The file's first bytes must be a PNG or JPEG. One within
// channel.ImageMost goes as it is when check passes it (remoteimage's Fetcher.Check: it decodes whole, at most
// remoteimage.Pictures.MaxPixels; a file cut short or broken would be refused by the chat app after its line had left
// the answer); a larger one goes through fit, which decodes it and must give a PNG or JPEG within channel.ImageMost.
// With check or fit nil, a picture that needs it is not sent.
func (r Root) Read(path string, check func([]byte) error, fit func([]byte) (*remoteimage.Image, error)) (channel.Blob, error) {
	if r.dir == "" {
		return channel.Blob{}, errNoRoot
	}
	if hasParent(path) {
		return channel.Blob{}, errParent
	}
	abs := path
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if r.home == "" {
			return channel.Blob{}, errNoHome
		}
		abs = filepath.Join(r.home, rest)
	}
	if !filepath.IsAbs(abs) {
		return channel.Blob{}, errRelative
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	_, data, _, err := localimage.Read(r.dir, abs)
	if err != nil {
		return channel.Blob{}, err
	}
	if mime, ok := jpegOrPNG(data); !ok {
		return channel.Blob{}, errType
	} else if len(data) <= channel.ImageMost {
		if check == nil {
			return channel.Blob{}, errNoCheck
		}
		if err := check(data); err != nil {
			return channel.Blob{}, err
		}
		return channel.Blob{MIME: mime, Data: data}, nil
	}
	if fit == nil {
		return channel.Blob{}, errTooLarge
	}
	img, err := fit(data)
	if err != nil {
		return channel.Blob{}, err
	}
	mime, ok := jpegOrPNG(img.Data)
	if !ok || len(img.Data) > channel.ImageMost {
		return channel.Blob{}, errTooLarge
	}
	return channel.Blob{MIME: mime, Data: img.Data}, nil
}

// hasParent reports whether path has a ".." part, which Read refuses before it reads anything, even one that would
// stay inside the directory.
func hasParent(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(c rune) bool { return c == '/' || c == filepath.Separator }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// jpegOrPNG is the type data's first bytes say, when it is one a chat app shows: image/jpeg or image/png.
func jpegOrPNG(data []byte) (string, bool) {
	mime, _, ok := botcard.DetectImageMIME(data)
	return mime, ok && (mime == "image/jpeg" || mime == "image/png")
}
