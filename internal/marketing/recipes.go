package marketing

import "fmt"

// Prebuilt automations (27 §2): ready to turn on, with emails written in
// the store's language. Abandoned checkout reminders are their own store
// feature (recovery.go); the automations page links to it.

// Recipe is a starting point for an automation.
type Recipe struct {
	Key         string  `json:"key"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Trigger     Trigger `json:"trigger"`
	Steps       []Step  `json:"steps"`
}

var recipeKeys = []string{"welcome", "thank_you", "win_back", "birthday", "vip"}

type recipeText struct {
	name, desc string
	emails     [][4]string // subject, preheader, heading, body
	button     string
	tag        string
	staff      string
}

// recipeEmails: how many emails each recipe sends (their text is
// recipe.<key>.email<n>.* in locales/<code>.json).
var recipeEmails = map[string]int{"welcome": 2, "thank_you": 2, "win_back": 2, "birthday": 1, "vip": 0}

// recipeTextIn reads a recipe's text in locale (English where missing).
func recipeTextIn(key, locale string) recipeText {
	p := "recipe." + key + "."
	t := recipeText{name: msgs.T(locale, p+"name"), desc: msgs.T(locale, p+"description"), button: msgs.T(locale, p+"button"),
		tag: msgs.T(locale, p+"tag"), staff: msgs.T(locale, p+"staff")}
	for n := 1; n <= recipeEmails[key]; n++ {
		var e [4]string
		for i, f := range []string{"subject", "preheader", "heading", "body"} {
			e[i] = msgs.T(locale, fmt.Sprintf("%semail%d.%s", p, n, f))
		}
		t.emails = append(t.emails, e)
	}
	return t
}

func recipeEmail(t recipeText, i int, discount bool) Step {
	e := t.emails[i]
	blocks := []Block{{Type: BlockHeader}, {Type: BlockHeading, Text: e[2]}, {Type: BlockText, Text: e[3]}}
	if discount {
		blocks = append(blocks, Block{Type: BlockDiscount, Code: "{{discount_code}}"})
	}
	blocks = append(blocks, Block{Type: BlockButton, Text: t.button, URL: "/collections/all"})
	return Step{Type: StepSendEmail, Subject: e[0], Preheader: e[1], Content: &Content{Blocks: blocks}}
}

// recipe builds a recipe in the store's language.
func recipe(key, locale string) (Recipe, bool) {
	if _, ok := recipeEmails[key]; !ok {
		return Recipe{}, false
	}
	t := recipeTextIn(key, locale)
	r := Recipe{Key: key, Name: t.name, Description: t.desc}
	notOrdered := Step{Type: StepCondition, Condition: "not_ordered_since_start"}
	switch key {
	case "welcome":
		r.Trigger = Trigger{Type: TriggerSubscribed}
		r.Steps = []Step{{Type: StepIssueDiscount, Percent: 10, Days: 14}, recipeEmail(t, 0, true), {Type: StepWait, Hours: 72}, notOrdered,
			recipeEmail(t, 1, true)}
	case "thank_you":
		r.Trigger = Trigger{Type: TriggerFirstOrder}
		r.Steps = []Step{{Type: StepWait, Hours: 1}, recipeEmail(t, 0, false), {Type: StepWait, Hours: 24 * 7}, recipeEmail(t, 1, false)}
	case "win_back":
		r.Trigger = Trigger{Type: TriggerWinBack, Days: 90}
		r.Steps = []Step{{Type: StepIssueDiscount, Percent: 15, Days: 14}, recipeEmail(t, 0, true), {Type: StepWait, Hours: 24 * 10}, notOrdered,
			recipeEmail(t, 1, true)}
	case "birthday":
		r.Trigger = Trigger{Type: TriggerBirthday}
		r.Steps = []Step{{Type: StepIssueDiscount, Percent: 20, Days: 7}, recipeEmail(t, 0, true)}
	case "vip":
		r.Trigger = Trigger{Type: TriggerOrder}
		r.Steps = []Step{{Type: StepCondition, Condition: "not_has_tag", Value: t.tag}, {Type: StepCondition, Condition: "total_spent_gte", Value: "1000"},
			{Type: StepAddTag, Value: t.tag}, {Type: StepNotifyStaff, Title: t.staff}}
	}
	return r, true
}

// Recipes lists the prebuilt automations in the store's language.
func Recipes(locale string) []Recipe {
	out := make([]Recipe, 0, len(recipeKeys))
	for _, k := range recipeKeys {
		if r, ok := recipe(k, locale); ok {
			out = append(out, r)
		}
	}
	return out
}
