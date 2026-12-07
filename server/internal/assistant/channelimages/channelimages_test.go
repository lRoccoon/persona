package channelimages

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
)

// takeAll is Take with every picture sent as its address, recording what was asked, and named "[alt address]".
func takeAll(text string) (string, []channel.Blob, []string) {
	var asked []string
	out, blobs := Take(text, func(_, address string) (channel.Blob, bool) {
		asked = append(asked, address)
		return channel.Blob{MIME: "image/png", Data: []byte(address)}, true
	}, func(alt, address string) string { return "[" + alt + " " + address + "]" })
	return out, blobs, asked
}

// blockImages takes a line of nothing but pictures, and no other.
func TestBlockImages(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{"![a](https://x.example/a.png)", []string{"https://x.example/a.png"}},
		{`![a](https://x.example/a.png "title")  ![](<https://x.example/b.png>)`, []string{"https://x.example/a.png", "https://x.example/b.png"}},
		{"![a](/home/me/.persona/assistant/a.png)", []string{"/home/me/.persona/assistant/a.png"}},
		{"see ![a](https://x.example/a.png)", nil},
		{"![a](https://x.example/a.png) and more", nil},
		{"[a](https://x.example/a.png)", nil},
		{"", nil},
	} {
		pics, ok := blockImages(c.line)
		var got []string
		for _, p := range pics {
			got = append(got, p.address)
		}
		if ok != (c.want != nil) || strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%q: %v %v", c.line, got, ok)
		}
	}
}

func TestListItemContentColumn(t *testing.T) {
	for _, c := range []struct {
		line    string
		content int
		ok      bool
	}{
		{"- a", 2, true}, {"* a", 2, true}, {"+ a", 2, true}, {"1. a", 3, true}, {"10) a", 4, true},
		{"  - a", 4, true}, {"-   a", 4, true}, {"-      a", 2, true}, {"-", 2, true}, {"1.", 3, true},
		{"-a", 0, false}, {"1.a", 0, false}, {"1234567890. a", 0, false}, {"text", 0, false},
		{"- - -", 0, false}, {"***", 0, false}, {"![x](https://pics.example/x.png)", 0, false},
	} {
		content, ok := listItem(c.line)
		if ok != c.ok || (ok && content != c.content) {
			t.Errorf("listItem(%q) = %d, %v; want %d, %v", c.line, content, ok, c.content, c.ok)
		}
	}
}

// Pictures in an indented code block (four spaces or a tab) stay text and are never asked for; a picture indented up
// to three spaces is still a block image (#11986, review of #12158).
func TestTakeLeavesIndentedCodeAlone(t *testing.T) {
	text, blobs, asked := takeAll(strings.Join([]string{
		"这样写：",
		"",
		"    ![示意](https://pics.example/code.png)",
		"",
		"\t![制表符](https://pics.example/tab.png)",
		"",
		"   ![图](https://pics.example/chart.png)",
	}, "\n"))
	if len(blobs) != 1 || len(asked) != 1 || !strings.Contains(asked[0], "chart.png") {
		t.Fatalf("sent %d, asked %v", len(blobs), asked)
	}
	for _, want := range []string{"    ![示意](https://pics.example/code.png)", "\t![制表符](https://pics.example/tab.png)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chart.png") {
		t.Errorf("text:\n%s", text)
	}
}

// A picture indented under a list item, after a blank line, is a paragraph of that item, not code (CommonMark: an
// item's code needs four columns past its content), so it is sent; four columns past the item's content it is code
// and stays text.
func TestTakeSendsPicturesUnderListItems(t *testing.T) {
	text, blobs, asked := takeAll(strings.Join([]string{
		"Steps:",
		"",
		"10. Open the page",
		"",
		"    ![shot](https://pics.example/list.png)",
		"",
		"- Then the menu",
		"",
		"  ![menu](https://pics.example/bullet.png)",
		"",
		"      ![code](https://pics.example/item-code.png)",
		"",
		"  1. A nested step",
		"",
		"     ![nested](https://pics.example/nested.png)",
		"",
		"  ```",
		"  ![fenced](https://pics.example/item-fence.png)",
		"  ```",
		"",
		"Done.",
		"",
		"    ![after](https://pics.example/after.png)",
	}, "\n"))
	if len(blobs) != 3 || len(asked) != 3 {
		t.Fatalf("sent %d, asked %v", len(blobs), asked)
	}
	for _, want := range []string{"      ![code](https://pics.example/item-code.png)", "  ![fenced](https://pics.example/item-fence.png)",
		"    ![after](https://pics.example/after.png)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"list.png", "bullet.png", "nested.png"} {
		if strings.Contains(text, gone) {
			t.Errorf("text still has %s:\n%s", gone, text)
		}
	}
}

// Three backticks four columns in, continuing a paragraph, are text of that paragraph (CommonMark), not a fence, so
// the picture after them is still sent.
func TestTakeFenceNeedsLessThanFourColumns(t *testing.T) {
	text, blobs, _ := takeAll("Run this:\n    ```\n\n![shot](https://pics.example/after-fence.png)")
	if len(blobs) != 1 || strings.Contains(text, "after-fence.png") {
		t.Fatalf("sent %d, text:\n%s", len(blobs), text)
	}
}

// Text with no block image comes back as it is, with no pictures and nothing asked.
func TestTakeLeavesTextWithoutBlockImages(t *testing.T) {
	in := "行内 ![内联](https://pics.example/inline.png) 留着\n\n```\n![代码](/home/me/a.png)\n```"
	text, blobs, asked := takeAll(in)
	if text != in || blobs != nil || asked != nil {
		t.Fatalf("got %q %v %v", text, blobs, asked)
	}
}
