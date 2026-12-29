package main

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

const healthItemConsent = "Explain that the item will appear on the Health page and ask once with ask_user. After consent, call health_intake add_item"

// intakeListGuidance is optional while the item settings are unavailable.
// Intake history remains readable independently of those settings.
func intakeListGuidance(ctx context.Context, in *intake.Intake) string {
	state, err := in.Items(ctx)
	if err != nil {
		return ""
	}
	return healthGuidance(state.Items)
}

func healthGuidance(items []intake.ItemID) string {
	var disabled []string
	for _, item := range intake.Catalog {
		if !slices.Contains(items, item.ID) {
			disabled = append(disabled, string(item.ID))
		}
	}
	guidance := []string{
		"Enabled Health items: " + healthItemNames(itemsToStrings(items)) + ".",
		"Disabled Health items: " + healthItemNames(disabled) + ".",
	}
	if len(disabled) > 0 {
		guidance = append(guidance, healthItemConsent+" with the requested item ID.")
	}

	protein := slices.Contains(items, intake.ItemProtein)
	var amounts []string
	if slices.Contains(items, intake.ItemWater) {
		amounts = append(amounts, "water in ml")
	}
	if protein {
		amounts = append(amounts, "protein in g")
	}
	if len(amounts) > 0 {
		guidance = append(guidance, "Use health_intake log directly for stated amounts ("+strings.Join(amounts, ", ")+"). "+
			"Confirm estimated amounts with ask_user before logging. Check health_intake list before retrying an uncertain log.")
	}
	if protein {
		guidance = append(guidance, "When protein sync is on, Apple Health's protein total already includes Persona's synced protein. Keep the two totals separate.")
	}
	if slices.Contains(items, intake.ItemStrength) {
		guidance = append(guidance,
			"Use health_strength find to match exercise names or aliases. If there is no match for the equipment, use create and keep the user's term as an alias. "+
				"If the weight rule is missing, ask how the weight counts and save it with update.",
			"Use health_strength draft for a full workout or estimated sets and wait for confirmation on the card. "+
				"Direct log records sets and may leave the workout count unchanged. Ask for missing weights or reps. "+
				"Check health_strength history before retrying an uncertain log.")
	}
	return strings.Join(guidance, " ")
}

func healthItemNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func disabledHealthItemGuidance(name string, id intake.ItemID) string {
	return name + " is not added to Health. " + healthItemConsent + " with item=" + string(id) + ", then retry."
}

func (svc *service) strengthItemGuidance(ctx context.Context) string {
	const unavailable = "Could not check whether strength training is enabled. Check the Health page before recording."
	in := svc.currentIntake()
	if in == nil {
		return unavailable
	}
	state, err := in.Items(ctx)
	if err != nil {
		return unavailable
	}
	if slices.Contains(state.Items, intake.ItemStrength) {
		return ""
	}
	return disabledHealthItemGuidance("Strength training", intake.ItemStrength)
}
