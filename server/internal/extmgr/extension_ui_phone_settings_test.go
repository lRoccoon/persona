package extmgr

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// Any extension page may link to the phone's own settings, matched exactly; every look-alike stays refused, and the
// links that were allowed before are unchanged.
func TestCheckOpenURLPhoneSettingsExactOnly(t *testing.T) {
	page := extension.UIItem{ID: "home", Placement: "extension_page"}
	for _, ok := range []string{
		extension.PhoneSettingsURL,
		extension.SettingsURL("example-phone"),
		"https://example.com/docs",
		"",
	} {
		if err := checkOpenURL("example-phone", nil, page, "", ok); err != nil {
			t.Errorf("checkOpenURL(%q) = %v, want allowed", ok, err)
		}
	}
	for _, bad := range []string{
		"persona://settings/connectors/phone/",
		"persona://settings/connectors/phone?tab=safety",
		"persona://settings/connectors/phone#section",
		"persona://settings/connectors/phone/extra",
		"persona://settings/connectors/phone/../mail",
		"persona://settings/connectors/PHONE",
		"PERSONA://settings/connectors/phone",
		" persona://settings/connectors/phone",
		"persona://settings/connectors/phone ",
		"persona://settings/connectors/mail",
		"persona://settings/connectors",
		"persona://user@settings/connectors/phone",
		"persona://settings/extensions/another-extension",
		"http://settings/connectors/phone",
		"intent://settings/connectors/phone",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"tel:+15550100",
	} {
		if err := checkOpenURL("example-phone", nil, page, "", bad); err == nil {
			t.Errorf("checkOpenURL(%q) allowed, want refused", bad)
		}
	}
}

// Every placement gets the same exact link, and nothing more.
func TestCheckOpenURLPhoneSettingsEveryPlacement(t *testing.T) {
	for _, placement := range []string{"extension_page", "nav_page", "inbox_item", "widget"} {
		item := extension.UIItem{ID: "x", Placement: placement}
		if err := checkOpenURL("example-phone", nil, item, "item-1", extension.PhoneSettingsURL); err != nil {
			t.Errorf("%s: checkOpenURL(phone settings) = %v, want allowed", placement, err)
		}
		if err := checkOpenURL("example-phone", nil, item, "item-1", extension.PhoneSettingsURL+"/x"); err == nil {
			t.Errorf("%s: a path under the phone settings link was allowed", placement)
		}
	}
}
