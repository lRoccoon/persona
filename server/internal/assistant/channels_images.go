package assistant

import (
	"context"
	"net/url"

	"github.com/nwverse/persona/server/internal/assistant/channelimages"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// Pictures in an answer to a channel that sends them (#11986, docs/extensions/channels.md "Capabilities"):
// channelimages takes the pictures on lines of their own out of the text, and this says where each comes from. A web
// address is fetched as the apps' pictures are, through remoteimage (the open internet only, checked and scaled), so a
// channel never makes the manager fetch an address the apps would not. A file on this computer is another source
// (#14462), which the apps do not draw: only in an answer the owner alone sees (channel.PrivateReply: not a group, a
// topic, a mention in someone else's chat or a push), only on a computer whose node this manager starts itself (a local
// computer), and only from this manager's assistant directory there, by real path (channelimages.Root). Any other
// picture is named with its address.

// channelImageSides are the long sides a picture a channel sends is drawn at, the first whose picture fits ImageMost:
// as large as a remote image gets, then smaller (each drawn from the source remoteimage keeps).
var channelImageSides = []int{2048, 1024, 512}

// channelImages takes the pictures on lines of their own out of an answer to a channel that sends them, fetched (or
// read from local) and fitted to the channel's limits. text is the answer without them, a picture not sent named in
// its place.
func (s *Service) channelImages(ctx context.Context, id, text string, local channelimages.Root) (string, []channel.Blob) {
	lang := s.lang(ctx)
	return channelimages.Take(text, func(_, address string) (channel.Blob, bool) {
		if channelimages.IsLocal(address) {
			return s.channelLocalImage(ctx, id, local, address)
		}
		return s.channelImage(ctx, id, address)
	}, func(alt, address string) string {
		return i18n.T(lang, "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim(alt), "url": i18n.Verbatim(address)})
	})
}

// channelLocalRoot is where an answer's pictures may be read on this computer: this manager's assistant directory on
// machine when machine is local (its node is this manager's own child, so the manager opens the files the
// conversation wrote), the zero Root for any other.
func (s *Service) channelLocalRoot(ctx context.Context, machine string) channelimages.Root {
	if d, ok := s.device(ctx, machine); ok && d.Kind == "local" {
		return channelimages.NewRoot(s.assistantCwd(d), d.Home)
	}
	return channelimages.Root{}
}

// channelLocalImage is the picture at path on this computer as a channel sends it (channelimages.Root.Read), decoded
// whole or made smaller by remoteimage in its decode slots; false when local reads none or it is not one to send.
func (s *Service) channelLocalImage(ctx context.Context, id string, local channelimages.Root, path string) (channel.Blob, bool) {
	var check func([]byte) error
	var fit func([]byte) (*remoteimage.Image, error)
	if s.remoteImages != nil {
		check = func(data []byte) error { return s.remoteImages.Check(ctx, data) }
		fit = func(data []byte) (*remoteimage.Image, error) { return s.remoteImages.Fit(ctx, data, channel.ImageMost) }
	}
	blob, err := local.Read(path, check, fit)
	if err != nil {
		s.logf("channels: %s: a picture of the answer on this computer was not sent: %v", id, err)
		return channel.Blob{}, false
	}
	return blob, true
}

// channelImage is the picture at address as a channel sends it: JPEG or PNG, at most ImageMost. ok is false for an
// address that isn't on the open internet, a type the chat app can't show (HEIC, AVIF) and a fetch that failed.
func (s *Service) channelImage(ctx context.Context, id, address string) (channel.Blob, bool) {
	get := s.channelPicture
	if get == nil && s.remoteImages != nil {
		get = s.remoteImages.Get
	}
	if get == nil {
		return channel.Blob{}, false
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return channel.Blob{}, false
	}
	for _, side := range channelImageSides { // a smaller size when a picture's detail keeps it over the limit
		img, err := get(ctx, "channel:"+id, address, side)
		if err != nil {
			s.logf("channels: %s: a picture of the answer was not fetched: %v", id, err)
			return channel.Blob{}, false
		}
		if img.Type != "image/jpeg" && img.Type != "image/png" {
			return channel.Blob{}, false
		}
		if len(img.Data) <= channel.ImageMost {
			return channel.Blob{MIME: img.Type, Data: img.Data}, true
		}
	}
	return channel.Blob{}, false
}
