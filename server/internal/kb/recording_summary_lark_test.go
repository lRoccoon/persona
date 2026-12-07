package kb

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestRecordingSummaryForLarkMeetingBotDescribesBotNotPhone(t *testing.T) {
	m := &captureModel{reply: `{"title":"线上性能评审","summary":"## 这是什么\n通过飞书会议机器人记录的线上性能评审。\n\n## 要点\n- 14:00 评审性能报告\n\n## 待办和未决\n无",` +
		`"one_line":"线上性能评审","importance":"P2","relevance":60,"tags":["performance"]}`}
	e := goldenEngine(t, m)
	now := time.Date(2026, 11, 10, 15, 0, 0, 0, goldenZone)
	u := recUpload(1, now.Add(-time.Hour), true, "我们看一下刚才分享的性能报告。")
	u.Device = recordingwire.DeviceLark
	putRecording(t, e, recID, u, now)

	if n := e.SummarizeRecordings(context.Background(), 3); n != 1 || len(m.calls) != 1 {
		t.Fatalf("summarized %d in %d calls", n, len(m.calls))
	}
	system, user := m.calls[0][0], m.calls[0][1]
	if !strings.Contains(system, "飞书会议机器人") || strings.Contains(system, "用手机或手表录下") {
		t.Errorf("lark system prompt wrongly mentions phone/watch:\n%s", system)
	}
	if !strings.Contains(user, "飞书会议机器人录的") || strings.Contains(user, "手机录的") {
		t.Errorf("lark user prompt wrongly mentions phone:\n%s", user)
	}
}
