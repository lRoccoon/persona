//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// picturesRig is an assistant with a connected plain channel "examplechat" that sends pictures when imagesOut, in
// zh-Hans. It records what channels.send got and which pictures were fetched at which size; a fetch of an address
// under /missing fails, one under /heic is a HEIC, one under /big is over the limit at 2048 px.
func picturesRig(t *testing.T, imagesOut bool) (*Service, func() []map[string]any, func() []string) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.hello.Locale = "zh-Hans"
	var mu sync.Mutex
	var sends []map[string]any
	var fetched []string
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 3500,
				Asks: channel.AsksText, Push: true, ImagesOut: imagesOut}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		sends = append(sends, m)
		mu.Unlock()
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	s.channelPicture = func(_ context.Context, caller, rawURL string, size int) (*remoteimage.Image, error) {
		mu.Lock()
		fetched = append(fetched, fmt.Sprintf("%s %s %d", caller, rawURL, size))
		mu.Unlock()
		switch {
		case strings.Contains(rawURL, "/missing"):
			return nil, &remoteimage.Error{Code: remoteimage.CodeFetchFailed, Status: 502, Detail: "gone"}
		case strings.Contains(rawURL, "/heic"):
			return &remoteimage.Image{Type: "image/heic", Data: []byte("heic")}, nil
		case strings.Contains(rawURL, "/big") && size >= 2048:
			return &remoteimage.Image{Type: "image/jpeg", Data: bytes.Repeat([]byte{1}, channel.ImageMost+1)}, nil
		}
		return &remoteimage.Image{Type: "image/jpeg", Data: []byte("jpeg:" + rawURL + fmt.Sprint(size))}, nil
	}
	return s, func() []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			return append([]map[string]any(nil), sends...)
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), fetched...)
		}
}

// images is what one channels.send carried as pictures: their types and decoded bytes.
func images(t *testing.T, send map[string]any) []channel.Blob {
	t.Helper()
	raw, _ := json.Marshal(send["images"])
	var out []channel.Blob
	if send["images"] != nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// An answer's pictures on lines of their own go to a channel that sends pictures as pictures, with its text; the ones
// in code and inline stay as text, and one that could not be fetched (or that the chat app can't show) is named with
// its address (#11986).
func TestChannelAnswerSendsItsPictures(t *testing.T) {
	s, sends, fetched := picturesRig(t, true)
	answer := strings.Join([]string{
		"结论：图在下面。",
		"",
		"![图表](https://pics.example/chart.png)",
		"",
		"![坏的](https://pics.example/missing.png) ![苹果格式](https://pics.example/heic.heic)",
		"",
		"```md",
		"![代码里的](https://pics.example/code.png)",
		"```",
		"行内 ![内联](https://pics.example/inline.png) 留着",
	}, "\n")
	if err := s.channelSend(context.Background(), "examplechat", "run-1", answer, channel.OutAnswer, "m1"); err != nil {
		t.Fatal(err)
	}
	got := sends()
	if len(got) != 1 {
		t.Fatalf("sent %d messages", len(got))
	}
	pics := images(t, got[0])
	if len(pics) != 1 || pics[0].MIME != "image/jpeg" || string(pics[0].Data) != "jpeg:https://pics.example/chart.png2048" {
		t.Fatalf("sent pictures %+v", pics)
	}
	lang := i18n.Lang("zh-Hans")
	text := got[0]["text"].(string)
	for _, want := range []string{
		"结论：图在下面。",
		i18n.T(lang, "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("坏的"), "url": i18n.Verbatim("https://pics.example/missing.png")}),
		i18n.T(lang, "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("苹果格式"), "url": i18n.Verbatim("https://pics.example/heic.heic")}),
		"![代码里的](https://pics.example/code.png)",
		"行内 ![内联](https://pics.example/inline.png) 留着",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chart.png") || strings.Contains(text, "\n\n\n") {
		t.Errorf("text:\n%s", text)
	}
	for _, f := range fetched() {
		if strings.Contains(f, "code.png") || strings.Contains(f, "inline.png") || !strings.HasPrefix(f, "channel:examplechat ") {
			t.Errorf("fetched %q", f)
		}
	}
}

// A channel that does not send pictures gets the answer as it is, and nothing is fetched; nor are notes and questions
// searched for pictures.
func TestChannelAnswerKeepsPicturesAsTextWithoutImagesOut(t *testing.T) {
	answer := "看图\n\n![图表](https://pics.example/chart.png)\n\n![本机](/Users/me/.persona/assistant/chart.png)"
	s, sends, fetched := picturesRig(t, false)
	if err := s.channelSend(context.Background(), "examplechat", "run-1", answer, channel.OutAnswer, ""); err != nil {
		t.Fatal(err)
	}
	s2, sends2, fetched2 := picturesRig(t, true)
	if err := s2.channelSend(context.Background(), "examplechat", "note-1", answer, channel.OutNote, ""); err != nil {
		t.Fatal(err)
	}
	for _, got := range [][]map[string]any{sends(), sends2()} {
		if len(got) != 1 || got[0]["text"] != answer || got[0]["images"] != nil {
			t.Fatalf("sent %v", got)
		}
	}
	if len(fetched())+len(fetched2()) != 0 {
		t.Fatalf("fetched %v %v", fetched(), fetched2())
	}
}

// At most ImagesMost pictures go; the rest are named. A picture whose detail keeps it over the limit is drawn smaller.
// An answer of nothing but pictures is sent with empty text.
func TestChannelAnswerPictureLimits(t *testing.T) {
	s, sends, fetched := picturesRig(t, true)
	var lines []string
	lines = append(lines, "![大图](https://pics.example/big.jpg)")
	for i := range channel.ImagesMost {
		lines = append(lines, fmt.Sprintf("![第%d张](https://pics.example/%d.png)", i, i))
	}
	if err := s.channelSend(context.Background(), "examplechat", "run-1", strings.Join(lines, "\n"), channel.OutPush, ""); err != nil {
		t.Fatal(err)
	}
	got := sends()
	pics := images(t, got[0])
	if len(got) != 1 || len(pics) != channel.ImagesMost {
		t.Fatalf("sent %d messages, %d pictures", len(got), len(pics))
	}
	if string(pics[0].Data) != "jpeg:https://pics.example/big.jpg1024" {
		t.Fatalf("the big one: %q", pics[0].Data[:min(40, len(pics[0].Data))])
	}
	last := fmt.Sprintf("https://pics.example/%d.png", channel.ImagesMost-1)
	if text := got[0]["text"].(string); !strings.Contains(text, last) || strings.Contains(text, "big.jpg") {
		t.Fatalf("text %q", text)
	}
	if f := fetched(); len(f) != channel.ImagesMost+1 { // the big one twice, three more; the last never
		t.Fatalf("fetched %v", f)
	}

	s, sends, _ = picturesRig(t, true)
	if err := s.channelSend(context.Background(), "examplechat", "run-2", "![只有图](https://pics.example/only.png)", channel.OutAnswer, ""); err != nil {
		t.Fatal(err)
	}
	if got := sends(); len(got) != 1 || got[0]["text"] != "" || len(images(t, got[0])) != 1 {
		t.Fatalf("sent %v", got)
	}
}

// An address that isn't http(s) is not fetched.
func TestChannelImageOnlyFetchesWebAddresses(t *testing.T) {
	s, _, fetched := picturesRig(t, true)
	for _, a := range []string{"/Users/me/chart.png", "file:///etc/passwd", "data:image/png;base64,AAAA"} {
		if _, ok := s.channelImage(context.Background(), "examplechat", a); ok {
			t.Errorf("%q was sent", a)
		}
	}
	if f := fetched(); len(f) != 0 {
		t.Fatalf("fetched %v", f)
	}
}

// When no picture of an answer can be sent, each is still named by its address in its place: the Markdown image
// would show as code on a plain channel. With no fetcher at all it is the same (#11986, review of #12158).
func TestChannelAnswerNamesEveryPictureWhenNoneIsSent(t *testing.T) {
	answer := "看图\n\n![坏的](https://pics.example/missing.png)\n\n完"
	lang := i18n.Lang("zh-Hans")
	link := i18n.T(lang, "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("坏的"), "url": i18n.Verbatim("https://pics.example/missing.png")})
	s, sends, _ := picturesRig(t, true)
	s2, sends2, _ := picturesRig(t, true)
	s2.channelPicture, s2.remoteImages = nil, nil
	for i, svc := range []*Service{s, s2} {
		if err := svc.channelSend(context.Background(), "examplechat", "run-1", answer, channel.OutAnswer, ""); err != nil {
			t.Fatal(err)
		}
		got := [][]map[string]any{sends(), sends2()}[i]
		if len(got) != 1 || got[0]["images"] != nil || got[0]["text"] != "看图\n\n"+link+"\n\n完" {
			t.Fatalf("rig %d sent %v", i, got)
		}
	}
}

// pngImage is a small PNG that decodes.
func pngImage() []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 3)))
	return b.Bytes()
}

// localPicturesRig is an assistant of manager id whose channel "examplechat" of kind chat sends pictures, on the
// machine "server" of kind machine with a home of its own, its main conversation running in the directory named dir
// there. It records what channels.send got.
func localPicturesRig(t *testing.T, id, machine string, chat channel.Kind, dir string) (*Service, *fakeHub, func() []map[string]any, string) {
	t.Helper()
	home := t.TempDir()
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.hello.Locale = "zh-Hans"
	f.devices = []Device{{ID: "server", Name: "server", Kind: machine, Home: home, Online: true, Reachable: true}}
	f.sessions["server"] = []proto.Session{{SessionID: "m1", Cwd: filepath.Join(home, ".persona", dir), Assistant: true}}
	var mu sync.Mutex
	var sends []map[string]any
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: chat, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 3500,
				Asks: channel.AsksText, Push: true, ImagesOut: true}}}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		defer mu.Unlock()
		sends = append(sends, m)
		return map[string]any{}, nil
	})
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), ID: id}))
	return s, f, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return slices.Clone(sends) }, home
}

// An answer's picture saved in the assistant directory of a computer whose node the manager starts itself (#14462) goes
// as a picture, in a private reply (a chat of no kind, as WeChat's, or a direct one). That is the hub's own machine for
// the built-in manager (a Mac mini running the hub and its managers), and the same computer for another manager there,
// from its own directory only. A conversation on another computer, a group, a topic, a mention in someone else's chat
// and a push name it instead, indented code on the answer's first line stays code, and no node is asked for the file.
func TestChannelAnswerSendsPicturesFromThisComputer(t *testing.T) {
	for _, c := range []struct {
		name, id, machine string
		chat              channel.Kind
		kind              channel.ChatKind
		dir, answer       string
		push, sent        bool
	}{
		{"the built-in manager on the hub's machine", "assistant", "local", channel.KindIM, "", "assistant", "", false, true},
		{"the built-in manager, no id", "", "local", channel.KindIM, "", "assistant", "", false, true},
		{"a direct chat", "assistant", "local", channel.KindIM, channel.ChatKindDirect, "assistant", "", false, true},
		{"another manager on the same computer", "m-0c1fd5", "local", channel.KindIM, "", "assistant-m-0c1fd5", "", false, true},
		{"another manager, the built-in's directory", "m-0c1fd5", "local", channel.KindIM, "", "assistant", "", false, false},
		{"a conversation on another computer", "assistant", "link", channel.KindIM, "", "assistant", "", false, false},
		{"a group", "assistant", "local", channel.KindIM, channel.ChatKindGroup, "assistant", "", false, false},
		{"a topic", "assistant", "local", channel.KindIM, channel.ChatKindTopic, "assistant", "", false, false},
		{"a mention in someone else's chat", "assistant", "local", channel.KindMention, "", "assistant", "", false, false},
		{"a push", "assistant", "local", channel.KindIM, "", "assistant", "", true, false},
		{"indented code first", "assistant", "local", channel.KindIM, "", "assistant", "    ![图表](PATH)\n    cp a b", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, sends, home := localPicturesRig(t, c.id, c.machine, c.chat, c.dir)
			path := filepath.Join(home, ".persona", c.dir, "tmp-img", "chart.png")
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.MkdirAll(filepath.Join(home, ".persona", "assistant-m-0c1fd5"), 0o700),
				os.WriteFile(path, pngImage(), 0o600)); err != nil { // both managers' directories
				t.Fatal(err)
			}
			answer, ctx := strings.ReplaceAll(cmp.Or(c.answer, "图在下面。\n\n![图表](PATH)"), "PATH", path), context.Background()
			var err error
			if c.push {
				err = s.channelSend(ctx, "examplechat", "push-1", answer, channel.OutPush, "")
			} else {
				ext := channel.Message{ID: "m1", ChatID: string(c.kind), ChatKind: c.kind}.PluginRunExt(channel.View{Kind: c.chat})
				err = extensionSink{s: s, id: "examplechat"}.answer(ctx, &channel.Run{ID: "r1", MachineID: "server", Ext: ext}, answer, "", 0, false, false, "")
			}
			got := sends()
			if err != nil || len(got) != 1 {
				t.Fatalf("sent %v, %v", got, err)
			}
			pics, text := images(t, got[0]), got[0]["text"]
			link := i18n.T("zh-Hans", "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("图表"), "url": i18n.Verbatim(path)})
			want := map[bool]string{true: "图在下面。", false: "图在下面。\n\n" + link}[c.sent]
			if c.answer != "" {
				want = answer
			}
			if text != want || c.sent && (len(pics) != 1 || pics[0].MIME != "image/png") || !c.sent && pics != nil {
				t.Fatalf("sent %d pictures, text %q", len(pics), text)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if i := slices.IndexFunc(f.calls, func(c DeviceCall) bool { return strings.HasPrefix(c.Method, "file.") }); i >= 0 {
				t.Errorf("asked %s of %s", f.calls[i].Method, f.calls[i].Device)
			}
		})
	}
}

// The turn's prompt offers files of the working directory only where an answer's are read: a channel that sends
// pictures, not a mention, a local computer, and a conversation running in the assistant directory (not the health
// space's).
func TestChannelPromptOffersFilesOnlyWhereTheyAreSent(t *testing.T) {
	for _, c := range []struct {
		name, machine string
		chat          channel.Kind
		kind          channel.ChatKind
		dir           string
		want          bool
	}{
		{"the main conversation on the hub's machine", "local", channel.KindIM, "", "assistant", true},
		{"a conversation in the health space", "local", channel.KindIM, "", "health", false},
		{"a conversation on another computer", "link", channel.KindIM, "", "assistant", false},
		{"a group", "local", channel.KindIM, channel.ChatKindGroup, "assistant", false},
		{"a mention in someone else's chat", "local", channel.KindMention, "", "assistant", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, _, _ := localPicturesRig(t, "assistant", c.machine, c.chat, c.dir)
			v, _, err := s.pluginChannelNow(context.Background(), "examplechat")
			var turn *preparedChannelTurn
			if err == nil {
				turn, err = s.prepareChannelTurn(context.Background(), threadBindingRef{channel: "examplechat"}, v, channel.Message{ID: "m2", Text: "画个图", Owner: new(true), ChatID: string(c.kind), ChatKind: c.kind})
			}
			if err != nil || turn == nil {
				t.Fatalf("prepareChannelTurn: %+v %v", turn, err)
			}
			text, _ := turn.Send["text"].(string)
			if turn.Start != nil {
				text = turn.Start.Text
			}
			if got := strings.Contains(text, "存到你的工作目录里"); got != c.want || !strings.Contains(text, "画个图") {
				t.Fatalf("offered %v:\n%s", got, text)
			}
		})
	}
}
