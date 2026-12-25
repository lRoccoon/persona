package visiblewrite

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/entityref"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

func TestClosedEnumsRoundTrip(t *testing.T) {
	if (Audience{}).Valid() || (Audience{}).String() != "" {
		t.Fatal("zero Audience must be invalid")
	}
	if (ContentFormat{}).Valid() || (ContentFormat{}).String() != "" {
		t.Fatal("zero ContentFormat must be invalid")
	}
	for _, aud := range AllAudiences() {
		if !aud.Valid() {
			t.Fatalf("Audience %v invalid", aud)
		}
		parsed, ok := ParseAudience(aud.String())
		if !ok || parsed != aud {
			t.Fatalf("ParseAudience(%q) = (%v, %v)", aud.String(), parsed, ok)
		}
		raw, err := json.Marshal(aud)
		if err != nil {
			t.Fatalf("Marshal(%v): %v", aud, err)
		}
		var got Audience
		if err := json.Unmarshal(raw, &got); err != nil || got != aud {
			t.Fatalf("Unmarshal(%s) = (%v, %v)", raw, got, err)
		}
	}
	if _, ok := ParseAudience("public"); ok {
		t.Fatal("unexpected ParseAudience success for unknown value")
	}
	var badAud Audience
	if err := json.Unmarshal([]byte(`"public"`), &badAud); err == nil {
		t.Fatal("expected error unmarshaling unknown Audience")
	}
	if _, err := json.Marshal(Audience{}); err == nil {
		t.Fatal("expected error marshaling invalid Audience")
	}

	for _, f := range AllContentFormats() {
		if !f.Valid() {
			t.Fatalf("ContentFormat %v invalid", f)
		}
		parsed, ok := ParseContentFormat(f.String())
		if !ok || parsed != f {
			t.Fatalf("ParseContentFormat(%q) = (%v, %v)", f.String(), parsed, ok)
		}
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatalf("Marshal(%v): %v", f, err)
		}
		var got ContentFormat
		if err := json.Unmarshal(raw, &got); err != nil || got != f {
			t.Fatalf("Unmarshal(%s) = (%v, %v)", raw, got, err)
		}
	}
	var badFmt ContentFormat
	if err := json.Unmarshal([]byte(`"rtf"`), &badFmt); err == nil {
		t.Fatal("expected error unmarshaling unknown ContentFormat")
	}
}

func TestResolvePolicyPrecedenceAndFailClosed(t *testing.T) {
	// 1. Built-in always wins, even if a manifest tries to downgrade it.
	downgrade := &connectorwire.VisibleWritePolicy{
		Action:   "message_send",
		Audience: connectorwire.VisibleWriteAudienceOwnerInternal,
	}
	p := ResolvePolicy("message_send", downgrade, true)
	if p.Audience() != AudienceHumanExternal || !slices.Equal(p.VisibleTextFields(), []string{"text"}) {
		t.Fatalf("built-in must win over manifest downgrade: %+v", p)
	}

	// 2. Valid manifest policy for third-party connector action.
	extPolicy := &connectorwire.VisibleWritePolicy{
		Action:            "acme_comment",
		Audience:          connectorwire.VisibleWriteAudienceHumanExternal,
		Format:            connectorwire.VisibleWriteFormatMarkdown,
		VisibleTextFields: []string{"body"},
	}
	p = ResolvePolicy("acme_comment", extPolicy, true)
	if p.Audience() != AudienceHumanExternal || p.Format() != FormatMarkdown || !slices.Equal(p.VisibleTextFields(), []string{"body"}) {
		t.Fatalf("manifest policy = %+v", p)
	}

	// 3. Manifest human_external with empty or whitespace-only visible_text_fields falls back to common text fields.
	noFields := &connectorwire.VisibleWritePolicy{
		Action:            "acme_post",
		Audience:          connectorwire.VisibleWriteAudienceHumanExternal,
		VisibleTextFields: []string{" ", "\t"},
	}
	p = ResolvePolicy("acme_post", noFields, true)
	if p.Audience() != AudienceHumanExternal || len(p.VisibleTextFields()) == 0 {
		t.Fatalf("expected fallback visible text fields, got %+v", p)
	}

	// 4. Write action cannot be downgraded to read_only by a manifest -> fail-closed human_external.
	badWrite := &connectorwire.VisibleWritePolicy{
		Action:   "acme_send",
		Audience: connectorwire.VisibleWriteAudienceReadOnly,
	}
	p = ResolvePolicy("acme_send", badWrite, true)
	if p.Audience() != AudienceHumanExternal || len(p.VisibleTextFields()) == 0 {
		t.Fatalf("write action must fail-closed to human_external, got %+v", p)
	}

	// 5. Unknown write with no manifest -> fail-closed human_external; unknown read -> read_only.
	pWrite := ResolvePolicy("unknown_write", nil, true)
	if pWrite.Audience() != AudienceHumanExternal || len(pWrite.VisibleTextFields()) == 0 {
		t.Fatalf("unknown write must fail-closed to human_external: %+v", pWrite)
	}
	pRead := ResolvePolicy("unknown_read", nil, false)
	if pRead.Audience() != AudienceReadOnly {
		t.Fatalf("unknown read must resolve to read_only: %+v", pRead)
	}

	// 6. Defensive copies on getters.
	fields := pWrite.VisibleTextFields()
	fields[0] = "mutated"
	if pWrite.VisibleTextFields()[0] == "mutated" {
		t.Fatal("VisibleTextFields returned aliased slice")
	}
}

func TestExtractFieldValues(t *testing.T) {
	payload := []byte(`{
		"text": "hello top",
		"count": 42,
		"payload": {"body": "nested body", "ignored": true},
		"operations": [
			{"text": "op one", "content": "c one"},
			{"text": 123, "content": "c two"}
		],
		"questions": [
			{"body": "q1"},
			{"body": "q2"}
		],
		"changes": [
			{"ref": "r1", "field": "status", "value": "val1"}
		],
		"comments": [
			{"body": "comment body"}
		],
		"values": ["a", 99, "b"]
	}`)

	got := ExtractFieldValues(payload, []string{
		"text",
		"count",
		"payload.body",
		"payload.ignored",
		"operations[].text",
		"operations[].content",
		"questions[].body",
		"changes[].value",
		"comments[].body",
		"values[]",
		"missing.path",
	})
	want := []string{"hello top", "nested body", "op one", "c one", "c two", "q1", "q2", "val1", "comment body", "a", "b"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractFieldValues = %#v, want %#v", got, want)
	}

	// Malformed, empty, and non-object JSON must never panic and return nil.
	for _, bad := range [][]byte{nil, []byte(""), []byte("not json"), []byte(`{"text":`), []byte(`["a","b"]`), []byte(`"str"`), []byte(`123`), []byte(`null`)} {
		if res := ExtractFieldValues(bad, []string{"text"}); res != nil {
			t.Fatalf("ExtractFieldValues(%q) = %#v, want nil", string(bad), res)
		}
	}

	// P2-4: nested 2D array leaf expansion (larkcli:sheets.write) and blank strings not burning maxExtractedValues budget.
	var sb strings.Builder
	sb.WriteString(`{"values":[[`)
	for i := range 300 {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`"  "`)
	}
	sb.WriteString(`],["cell one","ticket 501410382"]]}`)
	sheetVals := ExtractFieldValues([]byte(sb.String()), []string{"values"})
	wantSheet := []string{"cell one", "ticket 501410382"}
	if !slices.Equal(sheetVals, wantSheet) {
		t.Fatalf("2D sheet ExtractFieldValues = %#v, want %#v", sheetVals, wantSheet)
	}
}

func TestExtractVisibleTextXMLAndHTML(t *testing.T) {
	t.Run("plain_and_markdown_unchanged", func(t *testing.T) {
		raw := "<b>501</b>410382"
		if got := ExtractVisibleText(raw, FormatPlain); got != raw {
			t.Fatalf("FormatPlain mutated text: %q", got)
		}
		if got := ExtractVisibleText(raw, FormatMarkdown); got != raw {
			t.Fatalf("FormatMarkdown mutated text: %q", got)
		}
	})

	t.Run("inline_concatenation_reconstructs_split_ids_without_glueing_blocks", func(t *testing.T) {
		xmlFrag := `<p block_id="501410382" data-user="usr_9f8e7d6c5b">已处理集群 <b>501</b><span>410</span><i>382</i> 的扩容</p><p>Block 123</p><p>456789</p>`
		got := ExtractVisibleText(xmlFrag, FormatXMLFragment)
		want := "已处理集群 501410382 的扩容\nBlock 123\n456789"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		obs := voicelint.ScanEntityIDs(got, voicelint.WithHandlePrefixes([]string{"usr_"}))
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("ScanEntityIDs = %+v, want %+v", obs, wantObs)
		}
	})

	t.Run("anchor_preserves_http_urls_for_redundant_id_detection_and_drops_non_http", func(t *testing.T) {
		html := `<p>See <a href="https://example.com/issues/501410382">Payment retry bug</a> and <a href="https://example.com/issues/501410383">ticket <b>501</b>410383</a> and <a href="javascript:alert(1)">click here</a> and <a href="mailto:ops@example.com">ops</a></p>`
		got := ExtractVisibleText(html, FormatHTML)
		if !strings.Contains(got, "[Payment retry bug](https://example.com/issues/501410382)") {
			t.Fatalf("expected readable markdown link in %q", got)
		}
		if !strings.Contains(got, "[ticket 501410383](https://example.com/issues/501410383)") {
			t.Fatalf("expected redundant-ID markdown link in %q", got)
		}
		if strings.Contains(got, "javascript:") || strings.Contains(got, "mailto:") {
			t.Fatalf("non-http href must not appear in extracted text: %q", got)
		}
		obs := voicelint.ScanEntityIDs(got)
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeREDUNDANTURLID, Count: 1},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("ScanEntityIDs = %+v, want %+v", obs, wantObs)
		}
	})

	t.Run("skips_non_visible_subtrees_and_handles_code_and_pre", func(t *testing.T) {
		html := `
			<script>const ticket = 501410382;</script>
			<style>.id-501410383 { color: red; }</style>
			<svg><text>501410384</text></svg>
			<formula>SUM(501410385)</formula>
			<math><mn>501410386</mn></math>
			<template><div>501410387</div></template>
			<noscript>501410388</noscript>
			<p>Check <code>501410389</code> and run <code>fmt.Println(501410390)</code></p>
			<pre><code>SELECT * FROM jobs WHERE id = 501410391;</code></pre>
		`
		got := ExtractVisibleText(html, FormatHTML)
		obs := voicelint.ScanEntityIDs(got)
		// Only the backtick-laundered bare ID 501410389 should be flagged!
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 1},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("extracted=%q obs=%+v, want %+v", got, obs, wantObs)
		}
	})

	t.Run("table_narrative_cells_scanned_while_formula_and_machine_columns_exempt", func(t *testing.T) {
		html := `
			<table>
				<thead>
					<tr>
						<th>Ticket ID</th>
						<th>本周进展</th>
						<th>Formula</th>
						<th>Date</th>
						<th>Count</th>
					</tr>
				</thead>
				<tbody>
					<tr>
						<td>501410382</td>
						<td>已完成集群 <b>501</b>410383 扩容，待灰度观察</td>
						<td formula="=SUM(E2:E10)">=SUM(E2:E10)</td>
						<td>2026-12-14</td>
						<td>1200000</td>
					</tr>
					<tr>
						<td>工单 501410384 还在排查，原因待定位</td>
						<td>https://example.com/issues/501410385</td>
						<td>=AVERAGE(E2:E10)</td>
						<td>2026-12-15</td>
						<td>99.5%</td>
					</tr>
				</tbody>
			</table>
		`
		got := ExtractVisibleText(html, FormatHTML)
		obs := voicelint.ScanEntityIDs(got)
		// Row 1 col 0 ("501410382" under Ticket ID) -> exempt;
		// Row 1 col 1 ("已完成集群 501410383 扩容，待灰度观察" under 本周进展) -> FLAGGED;
		// Row 1 col 2 (formula) -> exempt; col 3 (ISO date) -> exempt; col 4 (atomic count under Count) -> exempt;
		// Row 2 col 0 ("工单 501410384 还在排查，原因待定位" multi-clause prose even under Ticket ID!) -> FLAGGED;
		// Row 2 col 1 (standalone URL) -> exempt; col 2 (leading '=') -> exempt; col 3 (date) -> exempt; col 4 (99.5%) -> exempt.
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 2},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("extracted=%q obs=%+v, want %+v", got, obs, wantObs)
		}
	})

	t.Run("table_without_headers_still_scans_narrative_and_bare_ids", func(t *testing.T) {
		html := `<table><tr><td>任务 501410382 已回滚</td><td>99.9%</td><td>42</td></tr></table>`
		got := ExtractVisibleText(html, FormatHTML)
		obs := voicelint.ScanEntityIDs(got)
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("extracted=%q obs=%+v, want %+v", got, obs, wantObs)
		}
	})

	t.Run("colspan_and_malformed_unclosed_fragment_fail_open", func(t *testing.T) {
		frag := `<table><tr><th colspan="2">ID</th><th>Notes</th></tr><tr><td>501410382</td><td>501410383</td><td>Check <b>501</b>410384`
		got := ExtractVisibleText(frag, FormatXMLFragment)
		obs := voicelint.ScanEntityIDs(got)
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 1},
		}
		if !slices.Equal(obs, wantObs) {
			t.Fatalf("extracted=%q obs=%+v, want %+v", got, obs, wantObs)
		}
	})

	t.Run("p1_1_html_and_xml_unescaped_lt_in_script_and_prose_never_truncate", func(t *testing.T) {
		htmlDoc := `<head><script>for (let i = 0; i < items.length; i++) { if (a < b) {} }</script></head><body><p>Latency < 50ms</p><p>Check ticket 501410382</p></body>`
		gotHTML := ExtractVisibleText(htmlDoc, FormatHTML)
		obsHTML := voicelint.ScanEntityIDs(gotHTML)
		wantObs := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1}}
		if !slices.Equal(obsHTML, wantObs) {
			t.Fatalf("HTML unescaped <: extracted=%q obs=%+v, want %+v", gotHTML, obsHTML, wantObs)
		}

		xmlFrag := `<script>for (let i = 0; i < items.length; i++) {}</script><!-- ticket 501410389 --><p>Latency < 50ms and x<100</p><formula>a < 501410388</formula><p><![CDATA[Check ticket 501410382]]></p>`
		gotXML := ExtractVisibleText(xmlFrag, FormatXMLFragment)
		obsXML := voicelint.ScanEntityIDs(gotXML)
		if !slices.Equal(obsXML, wantObs) {
			t.Fatalf("XML unescaped </CDATA/comment: extracted=%q obs=%+v, want %+v", gotXML, obsXML, wantObs)
		}
	})

	t.Run("p1_2_adjacent_and_multiline_code_tags_do_not_bypass_or_swallow", func(t *testing.T) {
		adjacent := `<p><code>a</code><code>501410382</code></p>`
		gotAdj := ExtractVisibleText(adjacent, FormatHTML)
		obsAdj := voicelint.ScanEntityIDs(gotAdj)
		wantNum := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 1}}
		if !slices.Equal(obsAdj, wantNum) {
			t.Fatalf("adjacent <code>: extracted=%q obs=%+v, want %+v", gotAdj, obsAdj, wantNum)
		}

		multilineFence := "<p><code>foo\n``bar</code></p><p>Check ticket 501410382</p>"
		gotML := ExtractVisibleText(multilineFence, FormatHTML)
		obsML := voicelint.ScanEntityIDs(gotML)
		wantLab := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1}}
		if !slices.Equal(obsML, wantLab) {
			t.Fatalf("multiline <code> backticks: extracted=%q obs=%+v, want %+v", gotML, obsML, wantLab)
		}

		multilineSQL := "<p><code>SELECT 1;\n\nWHERE id = 501410382</code></p>"
		gotSQL := ExtractVisibleText(multilineSQL, FormatHTML)
		if obsSQL := voicelint.ScanEntityIDs(gotSQL); len(obsSQL) != 0 {
			t.Fatalf("multiline SQL <code> false positive: extracted=%q obs=%+v", gotSQL, obsSQL)
		}
	})

	t.Run("p1_3_spaceless_cjk_narrative_in_id_column_never_exempted", func(t *testing.T) {
		html := `<table><tr><th>单号</th><th>ID</th></tr><tr><td>工单501410382还在排查待定位</td><td>MR#256待合入</td></tr><tr><td>501410383</td><td>PROJ-123</td></tr></table>`
		got := ExtractVisibleText(html, FormatHTML)
		obs := voicelint.ScanEntityIDs(got)
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
		}
		if !slices.Equal(obs, want) {
			t.Fatalf("CJK prose in ID column: extracted=%q obs=%+v, want %+v", got, obs, want)
		}
	})

	t.Run("p1_4_href_cjk_and_delimiters_percent_encoded_no_false_positive", func(t *testing.T) {
		html := `<p><a href="https://example.com/wiki/周报/501410382">本周周报</a> and <a href="https://example.com/items?filter=[open]&amp;issue=501410383">Payment bug</a></p>`
		got := ExtractVisibleText(html, FormatHTML)
		if obs := voicelint.ScanEntityIDs(got); len(obs) != 0 {
			t.Fatalf("clean CJK/bracket href false positive: extracted=%q obs=%+v", got, obs)
		}
	})

	t.Run("p1_5_nbsp_and_zero_width_normalized_in_html_and_xml", func(t *testing.T) {
		dirty := `<p>Merged MR&nbsp;256 and ticket&nbsp;123456 and 501&#x200b;410382</p>`
		gotDirty := ExtractVisibleText(dirty, FormatHTML)
		obsDirty := voicelint.ScanEntityIDs(gotDirty)
		wantDirty := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
			{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 1},
		}
		if !slices.Equal(obsDirty, wantDirty) {
			t.Fatalf("NBSP/ZW dirty: extracted=%q obs=%+v, want %+v", gotDirty, obsDirty, wantDirty)
		}

		clean := `<p>LogID:&nbsp;2026121400012345 processed 1200000&nbsp;rows at $&nbsp;1200000</p>`
		gotClean := ExtractVisibleText(clean, FormatHTML)
		if obsClean := voicelint.ScanEntityIDs(gotClean); len(obsClean) != 0 {
			t.Fatalf("NBSP exemptions false positive: extracted=%q obs=%+v", gotClean, obsClean)
		}
	})

	t.Run("p1_6_bounded_nesting_and_skip_stack_recovery", func(t *testing.T) {
		nestedA := strings.Repeat(`<a href="https://example.com/x">`, 200) + `ticket 501410382` + strings.Repeat(`</a>`, 200)
		gotA := ExtractVisibleText(nestedA, FormatXMLFragment)
		if obs := voicelint.ScanEntityIDs(gotA); len(obs) != 1 || obs[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
			t.Fatalf("deep nested <a>: extracted=%q obs=%+v", gotA, obs)
		}

		nestedT := strings.Repeat(`<table><tr><td>`, 100) + `ticket 501410382` + strings.Repeat(`</td></tr></table>`, 100)
		gotT := ExtractVisibleText(nestedT, FormatXMLFragment)
		if obs := voicelint.ScanEntityIDs(gotT); len(obs) != 1 || obs[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
			t.Fatalf("deep nested <table>: extracted=%q obs=%+v", gotT, obs)
		}

		mismatchSkip := `<template><svg>501410389</template><p>Check ticket 501410382</p>`
		gotSkip := ExtractVisibleText(mismatchSkip, FormatXMLFragment)
		if obs := voicelint.ScanEntityIDs(gotSkip); len(obs) != 1 || obs[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
			t.Fatalf("skipStack mismatch recovery: extracted=%q obs=%+v", gotSkip, obs)
		}
	})

	t.Run("p2_3_formula_false_metric_comma_dot_rowspan_and_tbody_th", func(t *testing.T) {
		html := `
			<table>
				<thead>
					<tr><th>ID</th><th>Notes</th></tr>
				</thead>
				<tbody>
					<tr>
						<td rowspan="2">501410382</td>
						<td formula="false">501410383,501410384</td>
					</tr>
					<tr>
						<td>501410385.</td>
					</tr>
					<tr>
						<th>Notes</th>
						<td>501410386</td>
					</tr>
					<tr>
						<td>501410387</td>
						<td>1,200,000</td>
					</tr>
				</tbody>
			</table>
		`
		got := ExtractVisibleText(html, FormatHTML)
		obs := voicelint.ScanEntityIDs(got)
		// Row 0: col 0 "501410382" (ID col, rowspan=2) -> exempt; col 1 formula="false" "501410383,501410384" -> FLAGGED (2);
		// Row 1: col 0 skipped by rowspan -> col 1 "501410385." (Notes col, trailing dot rejected as metric) -> FLAGGED (1);
		// Row 2: <th>Notes</th> inside <tbody> MUST NOT overwrite col 0 header ("ID"); col 1 "501410386" (Notes col) -> FLAGGED (1);
		// Row 3: col 0 "501410387" still under "ID" header -> exempt; col 1 "1,200,000" valid 3-digit metric -> exempt.
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 4},
		}
		if !slices.Equal(obs, want) {
			t.Fatalf("p2_3 table semantics: extracted=%q obs=%+v, want %+v", got, obs, want)
		}
	})

	t.Run("nit_2_non_http_anchor_preserves_boundary_space", func(t *testing.T) {
		got := ExtractVisibleText(`<p>check<a href="#x"> 501410382</a></p>`, FormatHTML)
		if got != "check 501410382" {
			t.Fatalf("non-HTTP anchor spacing: got %q, want %q", got, "check 501410382")
		}
	})

	t.Run("pass2_p1_a_unclosed_quote_and_pi_linear_time", func(t *testing.T) {
		// Unclosed single quote must NOT disable subsequent tag parsing or leak later block_id attrs.
		unclosedSQ := `<p>Use <cmd flag='foo</p><p block_id="501410382">All good</p><p>Ticket <b>501</b>410382</p>`
		gotSQ := ExtractVisibleText(unclosedSQ, FormatXMLFragment)
		if strings.Contains(gotSQ, "block_id") {
			t.Fatalf("unclosed single quote leaked later block_id attr: %q", gotSQ)
		}
		obsSQ := voicelint.ScanEntityIDs(gotSQ)
		wantLab := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1}}
		if !slices.Equal(obsSQ, wantLab) {
			t.Fatalf("unclosed single quote: extracted=%q obs=%+v, want %+v", gotSQ, obsSQ, wantLab)
		}

		// Mirror case: unclosed double quote followed by single-quoted attr and split bold ID.
		unclosedDQ := `<p>Use <cmd flag="foo</p><p block_id='501410383'>All good</p><p>Ticket <b>501</b>410384</p>`
		gotDQ := ExtractVisibleText(unclosedDQ, FormatXMLFragment)
		if strings.Contains(gotDQ, "501410383") {
			t.Fatalf("unclosed double quote leaked later block_id attr: %q", gotDQ)
		}
		if obsDQ := voicelint.ScanEntityIDs(gotDQ); !slices.Equal(obsDQ, wantLab) {
			t.Fatalf("unclosed double quote: extracted=%q obs=%+v, want %+v", gotDQ, obsDQ, wantLab)
		}

		// Double-quoted attr containing valid single-quoted tag before a trailing unclosed single quote
		// must still parse the inner single-quoted tag cleanly when backtracking.
		nestedQuoted := `<x a="<p block_id='501410385'>Clean</p>" b='unclosed</p><p>Ticket <b>501</b>410386</p>`
		gotNested := ExtractVisibleText(nestedQuoted, FormatXMLFragment)
		if strings.Contains(gotNested, "501410385") {
			t.Fatalf("backtracked single-quoted attr leaked block_id: %q", gotNested)
		}
		if obsNested := voicelint.ScanEntityIDs(gotNested); !slices.Equal(obsNested, wantLab) {
			t.Fatalf("backtracked nested quote: extracted=%q obs=%+v, want %+v", gotNested, obsNested, wantLab)
		}

		// Linear-time guard for repeated unclosed '<?' and unclosed quotes (must not degrade to O(N^2)).
		start := time.Now()
		piPayload := strings.Repeat("<?", 50000) + "><p>Ticket 501410382</p>"
		gotPI := ExtractVisibleText(piPayload, FormatXMLFragment)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("repeated '<?' degraded non-linearly: took %v", elapsed)
		}
		if obsPI := voicelint.ScanEntityIDs(gotPI); !slices.Equal(obsPI, wantLab) {
			t.Fatalf("repeated '<?' dropped tail content: obs=%+v, want %+v", obsPI, wantLab)
		}
	})

	t.Run("pass2_p2_a_self_closing_td_th_advance_column_index", func(t *testing.T) {
		simple := `<table><tr><th>ID</th><th>Notes</th></tr><tr><td/><td>501410382</td></tr></table>`
		wantOne := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 1}}
		for _, format := range []ContentFormat{FormatXMLFragment, FormatHTML} {
			got := ExtractVisibleText(simple, format)
			if obs := voicelint.ScanEntityIDs(got); !slices.Equal(obs, wantOne) {
				t.Fatalf("%s simple <td/>: extracted=%q obs=%+v, want %+v", format, got, obs, wantOne)
			}
		}

		withSpans := `<table><tr><th/><th>ID</th><th>Notes</th></tr><tr><td colspan="2"/><td>501410383</td></tr><tr><td rowspan="2"/><td>501410384</td><td>501410385</td></tr><tr><td>501410386</td><td>501410387</td></tr></table>`
		wantThree := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARENUMERICID, Count: 3}}
		for _, format := range []ContentFormat{FormatXMLFragment, FormatHTML} {
			got := ExtractVisibleText(withSpans, format)
			if obs := voicelint.ScanEntityIDs(got); !slices.Equal(obs, wantThree) {
				t.Fatalf("%s <th/>/<td colspan/rowspan/>: extracted=%q obs=%+v, want %+v", format, got, obs, wantThree)
			}
		}
	})

	t.Run("pass2_p2_b_namespaced_raw_text_skip_elements", func(t *testing.T) {
		wantLab := []proto.VoiceLintObservation{{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1}}
		cases := []struct {
			name string
			xml  string
		}{
			{
				name: "ns_formula",
				xml:  `<ns:formula>SUM(A1:A2) < 501410389</ns:formula><p>Ticket 501410382</p>`,
			},
			{
				name: "ns_script_with_inner_other_close_tag",
				xml:  `<svg:script>const x = 501410388; if (a < b) return "</other>";</svg:script><p>Ticket 501410383</p>`,
			},
			{
				name: "uppercase_ns_style_with_trailing_space",
				xml:  `<NS:STYLE>.a { content: "501410387"; }</NS:STYLE ><p>Ticket 501410384</p>`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ExtractVisibleText(tc.xml, FormatXMLFragment)
				if obs := voicelint.ScanEntityIDs(got); !slices.Equal(obs, wantLab) {
					t.Fatalf("%s: extracted=%q obs=%+v, want %+v", tc.name, got, obs, wantLab)
				}
			})
		}
	})
}

func TestPrepareVisibleWrite(t *testing.T) {
	t.Run("non_human_external_audiences_skip_observation", func(t *testing.T) {
		for _, aud := range []Audience{AudienceReadOnly, AudienceMachineOrAdmin, AudienceOwnerInternal} {
			res := PrepareVisibleWrite(
				NewToolPolicy("internal_tool", aud, WithVisibleTextFields([]string{"text"})),
				WithArgsJSON([]byte(`{"text":"Check ticket 501410382 and MR 256"}`)),
			)
			if res.Checked() || res.HasFindings() || res.Audience() != aud {
				t.Fatalf("audience %s should skip check: checked=%v findings=%v", aud, res.Checked(), res.HasFindings())
			}
		}
	})

	t.Run("github_comment_respects_default_hash_autolink", func(t *testing.T) {
		pol, ok := LookupBuiltin("github_comment")
		if !ok {
			t.Fatal("missing github_comment builtin policy")
		}
		res := PrepareVisibleWrite(pol, WithArgsJSON([]byte(`{"repo":"org/repo","number":1,"body":"Follow-up to PR #42 and org/repo#120853343; see ticket 501410382"}`)))
		if !res.Checked() || !res.HasFindings() {
			t.Fatalf("expected checked with findings: %+v", res)
		}
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !slices.Equal(res.Observations(), want) {
			t.Fatalf("observations = %+v, want %+v", res.Observations(), want)
		}
	})

	t.Run("mail_send_extracts_plain_subject_text_and_html_body", func(t *testing.T) {
		pol, ok := LookupBuiltin("mail_send")
		if !ok {
			t.Fatal("missing mail_send builtin policy")
		}
		args := []byte(`{
			"subject": "Weekly update",
			"text": "Clean summary",
			"html": "<p block_id=\"999999999\">Completed task <b>501</b>410382 today.</p>"
		}`)
		res := PrepareVisibleWrite(pol, WithArgsJSON(args))
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !res.Checked() || !slices.Equal(res.Observations(), want) {
			t.Fatalf("mail_send observations = %+v, want %+v", res.Observations(), want)
		}
	})

	t.Run("handle_prefixes_human_refs_and_entityref_internal_key_leaks", func(t *testing.T) {
		pol, ok := LookupBuiltin("message_send")
		if !ok {
			t.Fatal("missing message_send builtin policy")
		}
		refLeaked, err := entityref.NewRef(
			"e1",
			entityref.KindCluster(),
			"501410382",
			entityref.IDRoleInternalKey(),
			entityref.WithDisplayName("Payments Prod"),
			entityref.WithDisplayURL("https://ops.example.com/clusters/501410382"),
		)
		if err != nil {
			t.Fatal(err)
		}
		refHuman, err := entityref.NewRef(
			"e2",
			entityref.KindTicket(),
			"ENG-42",
			entityref.IDRoleHumanReference(),
			entityref.WithDisplayName("ENG-42"),
			entityref.WithDisplayURL("https://tracker.example.com/ENG-42"),
		)
		if err != nil {
			t.Fatal(err)
		}
		handoff, err := entityref.NewHandoff("Updated cluster 501410382 cleanly", []entityref.Ref{refLeaked, refHuman})
		if err != nil {
			t.Fatal(err)
		}

		res := PrepareVisibleWrite(
			pol,
			WithArgsJSON([]byte(`{"text":"Synced ch_9f8e7d6c5b, echoed ch_11112222, cluster 501410382 ready"}`)),
			WithHandlePrefixes([]string{"ch_"}),
			WithHumanRefs([]string{"ch_11112222"}),
			WithEntityRefs([]entityref.Ref{refLeaked, refHuman}),
			WithHandoffPayload(handoff),
		)
		if !res.Checked() || !res.HasFindings() {
			t.Fatalf("expected checked with findings")
		}
		if res.InternalKeyLeakCount() != 1 {
			t.Fatalf("InternalKeyLeakCount = %d, want 1", res.InternalKeyLeakCount())
		}
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
			{Code: proto.VoiceLintObservationCodeRAWINTERNALHANDLE, Count: 1},
		}
		if !slices.Equal(res.Observations(), wantObs) {
			t.Fatalf("observations = %+v, want %+v", res.Observations(), wantObs)
		}
	})

	t.Run("larkcli_xml_block_replace_route_and_clean_write", func(t *testing.T) {
		pol, ok := LookupBuiltin("larkcli:docs.block_replace")
		if !ok {
			t.Fatal("missing larkcli:docs.block_replace builtin policy")
		}
		resClean := PrepareVisibleWrite(pol, WithDeltaText(`<p block_id="501410382"><a href="https://example.com/issues/501410382">Payment retry fix</a> shipped.</p>`))
		if !resClean.Checked() || resClean.HasFindings() {
			t.Fatalf("clean XML delta must produce zero findings, got obs=%+v leaks=%d", resClean.Observations(), resClean.InternalKeyLeakCount())
		}
		resDirty := PrepareVisibleWrite(pol, WithArgsJSON([]byte(`{"operations":[{"xml":"<p>Merged <b>MR</b> 256</p>"}]}`)))
		wantObs := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
		}
		if !resDirty.Checked() || !slices.Equal(resDirty.Observations(), wantObs) {
			t.Fatalf("dirty XML delta obs = %+v, want %+v", resDirty.Observations(), wantObs)
		}
	})

	t.Run("p2_1_clean_outgoing_text_not_polluted_by_dirty_upstream_handoff", func(t *testing.T) {
		pol, _ := LookupBuiltin("message_send")
		refLeaked, err := entityref.NewRef(
			"e1",
			entityref.KindCluster(),
			"501410382",
			entityref.IDRoleInternalKey(),
			entityref.WithDisplayName("Payments Prod"),
			entityref.WithDisplayURL("https://ops.example.com/clusters/501410382"),
		)
		if err != nil {
			t.Fatal(err)
		}
		dirtyHandoff, err := entityref.NewHandoff("Upstream raw summary leaked 501410382", []entityref.Ref{refLeaked})
		if err != nil {
			t.Fatal(err)
		}
		// Clean outgoing message must report 0 leaks even when upstream handoff summary was dirty.
		resClean := PrepareVisibleWrite(
			pol,
			WithArgsJSON([]byte(`{"text":"Payments Prod is healthy now."}`)),
			WithHandoffPayload(dirtyHandoff),
		)
		if !resClean.Checked() || resClean.InternalKeyLeakCount() != 0 || resClean.HasFindings() {
			t.Fatalf("clean outgoing text polluted by upstream handoff: leaks=%d obs=%+v", resClean.InternalKeyLeakCount(), resClean.Observations())
		}
		// Direct handoff-only inspection (empty outgoing text) still reports the handoff leak.
		resHandoffOnly := PrepareVisibleWrite(pol, WithHandoffPayload(dirtyHandoff))
		if !resHandoffOnly.Checked() || resHandoffOnly.InternalKeyLeakCount() != 1 {
			t.Fatalf("handoff-only inspection expected 1 leak, got %d", resHandoffOnly.InternalKeyLeakCount())
		}
	})

	t.Run("p2_2_unclosed_fence_in_earlier_field_does_not_swallow_later_field", func(t *testing.T) {
		pol, _ := LookupBuiltin("mail_send")
		args := []byte(`{
			"subject": "Status < 50ms latency",
			"text": "Log snippet:\n` + "```" + `\nunclosed code block",
			"html": "<p>Please review ticket 501410382</p>"
		}`)
		res := PrepareVisibleWrite(pol, WithArgsJSON(args))
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !res.Checked() || !slices.Equal(res.Observations(), want) {
			t.Fatalf("unclosed fence isolation failed: obs=%+v, want %+v", res.Observations(), want)
		}
	})

	t.Run("nit_3_title_and_subject_stay_plain_even_under_html_policy", func(t *testing.T) {
		pol := NewToolPolicy("custom_publish", AudienceHumanExternal,
			WithFormat(FormatHTML),
			WithVisibleTextFields([]string{"title", "html"}),
		)
		args := []byte(`{"title":"Check <ticket 501410382>","html":"<p>Clean body</p>"}`)
		res := PrepareVisibleWrite(pol, WithArgsJSON(args))
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !res.Checked() || !slices.Equal(res.Observations(), want) {
			t.Fatalf("title under HTML policy should stay plain: obs=%+v, want %+v", res.Observations(), want)
		}
	})

	t.Run("p2_4_sheets_2d_values_extracted_once_without_double_count", func(t *testing.T) {
		pol, ok := LookupBuiltin("larkcli:sheets.write")
		if !ok {
			t.Fatal("missing larkcli:sheets.write builtin policy")
		}
		res := PrepareVisibleWrite(pol, WithArgsJSON([]byte(`{"values":[["Header","Notes"],["row","Check ticket 501410382"]]}`)))
		want := []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBARELABELEDENTITYID, Count: 1},
		}
		if !res.Checked() || !slices.Equal(res.Observations(), want) {
			t.Fatalf("sheets 2D values obs=%+v, want %+v", res.Observations(), want)
		}
	})
}

func TestWorkspaceForkPolicyIsMachineOrAdmin(t *testing.T) {
	pol, ok := LookupBuiltin("workspace_fork")
	if !ok {
		t.Fatal("missing workspace_fork builtin policy")
	}
	if !pol.Valid() || pol.Audience() != AudienceMachineOrAdmin {
		t.Fatalf("LookupBuiltin(workspace_fork) = %+v, want AudienceMachineOrAdmin", pol)
	}
	resolved := ResolvePolicy("workspace_fork", nil, true)
	if resolved.Audience() != AudienceMachineOrAdmin {
		t.Fatalf("ResolvePolicy(workspace_fork, nil, true) = %+v, want AudienceMachineOrAdmin", resolved)
	}
	res := PrepareVisibleWrite(resolved, WithArgsJSON([]byte(`{"action":"fork","prompt":"Check ticket 501410382","title":"Candidate"}`)))
	if res.Checked() || len(res.Observations()) != 0 {
		t.Fatalf("workspace_fork should skip human-external visible-write observation, got checked=%v obs=%+v", res.Checked(), res.Observations())
	}
}

func TestReactionVisibleWriteAudience(t *testing.T) {
	policy, ok := LookupBuiltin("message_react")
	if !ok || policy.Audience() != AudienceOwnerInternal || len(policy.VisibleTextFields()) != 0 {
		t.Fatalf("message_react must stay in the owner conversation without external prose: %+v", policy)
	}
}
