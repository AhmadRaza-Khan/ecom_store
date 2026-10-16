package marketing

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

var recipeTexts = map[string]map[string]recipeText{
	"en": {
		"welcome": {name: "Welcome new subscribers", desc: "Greet new subscribers with a discount, and remind them if they haven't ordered after three days.",
			button: "Start shopping", emails: [][4]string{
				{"Welcome to {{store}}: here's 10% off", "A little thank-you for joining us.", "Welcome, {{first_name}}!",
					"Thanks for subscribing to {{store}}. Here's 10% off your first order. The code is good for 14 days."},
				{"Your 10% off is waiting", "Your welcome code is still good.", "Still thinking it over?",
					"Your welcome discount is still waiting for you. Take a look at what's new at {{store}}."}}},
		"thank_you": {name: "Thank first-time customers", desc: "Thank customers after their first order and invite them back a week later.",
			button: "Shop again", emails: [][4]string{
				{"Thank you for your first order, {{first_name}}", "We're so glad you found us.", "Thank you!",
					"We're thrilled you chose {{store}}. If you need anything with your order, just reply to this email."},
				{"Something new for you at {{store}}", "Picked for you.", "Back for more?",
					"We hope you're enjoying your order. Here's what's new in the store."}}},
		"win_back": {name: "Win back customers", desc: "Bring back customers who haven't ordered in 90 days with a time-limited discount.",
			button: "Come back and save", emails: [][4]string{
				{"We miss you, {{first_name}}: 15% off", "It's been a while.", "We miss you",
					"It's been a while since your last visit to {{store}}. Here's 15% off to welcome you back. The code is good for 14 days."},
				{"Last chance: your 15% off ends soon", "Don't miss it.", "Your discount ends soon",
					"Your welcome-back discount expires in a few days."}}},
		"birthday": {name: "Birthday discount", desc: "Send customers a birthday discount (needs their birth date in the customer's facts.birth_date metafield).",
			button: "Treat yourself", emails: [][4]string{
				{"Happy birthday, {{first_name}}! A gift from {{store}}", "Your birthday treat is inside.", "Happy birthday!",
					"To celebrate, here's 20% off anything at {{store}}. The code is good for 7 days."}}},
		"vip": {name: "Tag VIP customers", desc: "Tag customers as VIP once they spend over an amount, and tell your team.",
			tag: "VIP", staff: "{{first_name}} just became a VIP customer"},
	},
	"ar": {
		"welcome": {name: "الترحيب بالمشتركين الجدد", desc: "رحّب بالمشتركين الجدد بخصم، وذكّرهم إن لم يطلبوا بعد ثلاثة أيام.",
			button: "ابدأ التسوق", emails: [][4]string{
				{"أهلاً بك في {{store}}: خصم 10% لك", "شكراً لانضمامك إلينا.", "أهلاً {{first_name}}!",
					"شكراً لاشتراكك في {{store}}. إليك خصم 10% على طلبك الأول. الرمز صالح لمدة 14 يوماً."},
				{"خصم 10% بانتظارك", "رمز الترحيب ما زال صالحاً.", "ما زلت تفكر؟",
					"خصم الترحيب ما زال بانتظارك. اطّلع على الجديد في {{store}}."}}},
		"thank_you": {name: "شكر العملاء الجدد", desc: "اشكر العملاء بعد طلبهم الأول وادعُهم للعودة بعد أسبوع.",
			button: "تسوّق مجدداً", emails: [][4]string{
				{"شكراً لطلبك الأول يا {{first_name}}", "سعداء بتعرّفك علينا.", "شكراً لك!",
					"سعداء جداً باختيارك {{store}}. إن احتجت أي مساعدة بخصوص طلبك فقط رُدّ على هذه الرسالة."},
				{"جديد لك في {{store}}", "اخترناه لك.", "مستعد للمزيد؟",
					"نتمنى أن يعجبك طلبك. إليك الجديد في المتجر."}}},
		"win_back": {name: "استعادة العملاء", desc: "أعِد العملاء الذين لم يطلبوا منذ 90 يوماً بخصم لفترة محدودة.",
			button: "عُد ووفّر", emails: [][4]string{
				{"اشتقنا إليك يا {{first_name}}: خصم 15%", "مرّ وقت طويل.", "اشتقنا إليك",
					"مرّ وقت منذ زيارتك الأخيرة لـ {{store}}. إليك خصم 15% بمناسبة عودتك. الرمز صالح لمدة 14 يوماً."},
				{"الفرصة الأخيرة: خصم 15% ينتهي قريباً", "لا تفوّته.", "خصمك ينتهي قريباً",
					"خصم العودة ينتهي خلال أيام قليلة."}}},
		"birthday": {name: "خصم عيد الميلاد", desc: "أرسل للعملاء خصماً في عيد ميلادهم (يتطلب تاريخ الميلاد في الحقل facts.birth_date للعميل).",
			button: "دلّل نفسك", emails: [][4]string{
				{"عيد ميلاد سعيد يا {{first_name}}! هدية من {{store}}", "هديتك بالداخل.", "عيد ميلاد سعيد!",
					"احتفالاً بك، إليك خصم 20% على أي منتج في {{store}}. الرمز صالح لمدة 7 أيام."}}},
		"vip": {name: "وسم كبار العملاء", desc: "ضع وسم VIP للعملاء عند تجاوز إنفاقهم مبلغاً معيناً وأبلغ فريقك.",
			tag: "VIP", staff: "أصبح {{first_name}} من كبار العملاء"},
	},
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
	texts, ok := recipeTexts[baseLang(locale)]
	if !ok {
		texts = recipeTexts["en"]
	}
	t, ok := texts[key]
	if !ok {
		return Recipe{}, false
	}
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
