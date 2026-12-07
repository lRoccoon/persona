package db

// ModulesSettingKey is the settings row with the saved module choices for the next manager start.
const ModulesSettingKey = "modules"

// ModuleSwitch is the persisted JSON shape of the module choices.
type ModuleSwitch struct {
	Disabled []string `json:"disabled"`
	Enabled  []string `json:"enabled,omitempty"`
}
