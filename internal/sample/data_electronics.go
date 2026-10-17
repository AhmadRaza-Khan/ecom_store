package sample

func electronics() Dataset {
	audio, charging, cases := T{"Audio", "صوتيات"}, T{"Charging", "شحن"}, T{"Cases & protection", "أغطية وحماية"}
	wearables, computer, smart := T{"Wearables", "أجهزة قابلة للارتداء"}, T{"Computer accessories", "ملحقات الحاسوب"}, T{"Smart home", "المنزل الذكي"}
	gaming := T{"Gaming", "ألعاب"}
	y1, y2, m6 := T{"1 year", "سنة واحدة"}, T{"2 years", "سنتان"}, T{"6 months", "٦ أشهر"}
	black, white, blue := Value{T{"Black", "أسود"}, "#1f2023"}, Value{T{"White", "أبيض"}, "#eceae6"}, Value{T{"Blue", "أزرق"}, "#3b5b8c"}
	green, sand := Value{T{"Sage", "أخضر مريمي"}, "#7d9a86"}, Value{T{"Sand", "رملي"}, "#cdb48e"}
	model := func(vs ...string) Option {
		o := Option{Name: T{"Model", "الطراز"}}
		for _, v := range vs {
			o.Values = append(o.Values, Value{Name: T{v, v}})
		}
		return o
	}
	return Dataset{
		Industry: "electronics", Name: T{"Electronics", "إلكترونيات"}, BlogTitle: T{"Tech notes", "ملاحظات تقنية"}, FreeShipQAR: 250, Shipping: 20,
		Collections: []Collection{
			{Key: "new-arrivals", Title: T{"New arrivals", "وصل حديثاً"}, Body: T{"<p>Fresh gear, just in.</p>", "<p>أجهزة جديدة وصلت للتو.</p>"}, Art: "earbuds", Color: "#1f2023"},
			{Key: "audio", Title: T{"Audio", "صوتيات"}, Body: T{"<p>Earbuds, headphones and speakers.</p>", "<p>سماعات أذن ورأس ومكبرات صوت.</p>"}, Art: "headphones", Color: "#3b5b8c"},
			{Key: "charging", Title: T{"Charging", "شحن"}, Body: T{"<p>Keep everything topped up.</p>", "<p>حافظ على شحن كل أجهزتك.</p>"}, Art: "powerbank", Color: "#eceae6"},
			{Key: "under-100", Title: T{"Under 100", "أقل من ١٠٠"}, Body: T{"<p>Small upgrades, big difference.</p>", "<p>ترقيات صغيرة بفرق كبير.</p>"}, Art: "cable", Color: "#7d9a86", UnderQAR: 100},
		},
		Products: []Product{
			{Key: "clear-case", Art: "phonecase", Title: T{"Clear MagSafe Case", "غطاء شفاف ماج سيف"}, Body: T{"<p>Crystal-clear protection with built-in magnets and raised camera edges.</p>", "<p>حماية شفافة تماماً بمغناطيس مدمج وحواف مرتفعة للكاميرا.</p>"},
				Type: cases, Vendor: "Shield", Price: 89, Options: []Option{model("iPhone 15", "iPhone 15 Pro", "iPhone 16", "iPhone 16 Pro")}, Color: "#d8dde4", Grams: 60, Warranty: m6, Collections: []string{"new-arrivals"}, New: true},
			{Key: "silicone-case", Art: "phonecase", Title: T{"Silicone Case", "غطاء سيليكون"}, Body: T{"<p>Soft-touch silicone with a microfibre lining.</p>", "<p>سيليكون ناعم الملمس ببطانة من الألياف الدقيقة.</p>"},
				Type: cases, Vendor: "Shield", Price: 69, Options: []Option{{Name: optColour, Values: []Value{black, green, sand}}, model("iPhone 15", "iPhone 16")}, Grams: 50, Warranty: m6},
			{Key: "glass-protector", Art: "glass", Color: "#3b5b8c", Title: T{"Tempered Glass Protector (2 pack)", "واقي شاشة زجاجي (قطعتان)"}, Body: T{"<p>9H glass with an alignment frame for a bubble-free fit.</p>", "<p>زجاج بصلابة 9H مع إطار تركيب لتثبيت بدون فقاعات.</p>"},
				Type: cases, Vendor: "Shield", Price: 49, Options: []Option{model("iPhone 15", "iPhone 16", "Galaxy S24")}, Grams: 40, Warranty: m6},
			{Key: "wireless-charger", Art: "charger", Title: T{"15W Wireless Charging Pad", "شاحن لاسلكي ١٥ واط"}, Body: T{"<p>Fast wireless charging for phones and earbuds, with a soft fabric top.</p>", "<p>شحن لاسلكي سريع للهواتف والسماعات بسطح من القماش الناعم.</p>"},
				Type: charging, Vendor: "Volt", Price: 119, Options: []Option{{Name: optColour, Values: []Value{white, black}}}, Grams: 150, Warranty: y1, Collections: []string{"charging"}},
			{Key: "power-bank", Art: "powerbank", Title: T{"20,000 mAh Power Bank", "بنك طاقة ٢٠٠٠٠ ملي أمبير"}, Body: T{"<p>Charges a phone four times over, with 30W USB-C fast charging.</p>", "<p>يشحن الهاتف أربع مرات، مع شحن سريع ٣٠ واط عبر USB-C.</p>"},
				Type: charging, Vendor: "Volt", Price: 169, CompareAt: 199, Options: []Option{{Name: optColour, Values: []Value{black, sand}}}, Grams: 380, Warranty: y1, Collections: []string{"charging"}, Stock: stockLow},
			{Key: "usbc-cable", Art: "cable", Color: "#eceae6", Title: T{"Braided USB-C Cable 2 m", "كابل USB-C مضفر ٢ متر"}, Body: T{"<p>A tough braided cable for 100W charging and fast data.</p>", "<p>كابل مضفر متين لشحن ١٠٠ واط ونقل بيانات سريع.</p>"},
				Type: charging, Vendor: "Volt", Price: 45, Grams: 80, Warranty: y1, Collections: []string{"charging"}},
			{Key: "car-charger", Art: "plug", Color: "#1f2023", Title: T{"Dual Car Charger 45W", "شاحن سيارة مزدوج ٤٥ واط"}, Body: T{"<p>Two USB-C ports to charge on the road.</p>", "<p>منفذا USB-C للشحن أثناء القيادة.</p>"},
				Type: charging, Vendor: "Volt", Price: 79, Grams: 60, Warranty: y1, Collections: []string{"charging"}},
			{Key: "earbuds", Art: "earbuds", Title: T{"Noise-Cancelling Earbuds", "سماعات أذن عازلة للضوضاء"}, Body: T{"<p>Active noise cancelling, 30 hours with the case and IPX4 sweat resistance.</p>", "<p>عزل نشط للضوضاء، ٣٠ ساعة مع العلبة ومقاومة للعرق IPX4.</p>"},
				Type: audio, Vendor: "Sada", Price: 399, CompareAt: 469, Options: []Option{{Name: optColour, Values: []Value{white, black}}}, Grams: 60, Warranty: y1, Collections: []string{"audio"}, New: true},
			{Key: "headphones", Art: "headphones", Title: T{"Over-Ear Headphones", "سماعات رأس"}, Body: T{"<p>Rich, balanced sound and memory-foam cushions for long listening.</p>", "<p>صوت غني ومتوازن ووسائد من الإسفنج الذكي للاستماع الطويل.</p>"},
				Type: audio, Vendor: "Sada", Price: 549, Options: []Option{{Name: optColour, Values: []Value{sand, black}}}, Grams: 260, Warranty: y2, Collections: []string{"audio"}},
			{Key: "speaker", Art: "speaker", Title: T{"Portable Bluetooth Speaker", "مكبر صوت بلوتوث محمول"}, Body: T{"<p>360° sound, 16-hour battery, waterproof for the beach.</p>", "<p>صوت بزاوية ٣٦٠ درجة، بطارية ١٦ ساعة ومقاوم للماء للشاطئ.</p>"},
				Type: audio, Vendor: "Sada", Price: 289, Options: []Option{{Name: optColour, Values: []Value{blue, green, black}}}, Grams: 540, Warranty: y1, Collections: []string{"audio"}, Stock: stockMixed},
			{Key: "smartwatch", Art: "smartwatch", Title: T{"Active Smartwatch", "ساعة ذكية رياضية"}, Body: T{"<p>Heart rate, sleep and GPS workouts, with a week of battery.</p>", "<p>قياس نبض القلب والنوم وتمارين GPS، مع بطارية تدوم أسبوعاً.</p>"},
				Type: wearables, Vendor: "Nabd", Price: 699, Options: []Option{{Name: optColour, Values: []Value{black, green}}}, Grams: 90, Warranty: y2, New: true},
			{Key: "watch-band", Art: "smartwatch", Color: "#c8a27a", Title: T{"Sport Watch Band", "سوار ساعة رياضي"}, Body: T{"<p>A breathable sport band with a pin-and-tuck closure.</p>", "<p>سوار رياضي يسمح بالتهوية بإغلاق سهل.</p>"},
				Type: wearables, Vendor: "Nabd", Price: 59, Grams: 30, Warranty: m6},
			{Key: "laptop-sleeve", Art: "sleeve", Title: T{"Laptop Sleeve 14\"", "حافظة لابتوب ١٤ إنش"}, Body: T{"<p>Padded felt sleeve with a front pocket for chargers.</p>", "<p>حافظة مبطنة من اللباد مع جيب أمامي للشواحن.</p>"},
				Type: computer, Vendor: "Shield", Price: 129, Options: []Option{{Name: optColour, Values: []Value{{T{"Grey", "رمادي"}, "#8b8d90"}, blue}}}, Grams: 300, Warranty: m6},
			{Key: "phone-stand", Art: "stand", Color: "#b9bcc2", Title: T{"Aluminium Phone Stand", "حامل هاتف ألمنيوم"}, Body: T{"<p>An adjustable aluminium stand for calls, recipes and videos.</p>", "<p>حامل ألمنيوم قابل للتعديل للمكالمات والوصفات والفيديو.</p>"},
				Type: computer, Vendor: "Shield", Price: 75, Grams: 220, Warranty: y1},
			{Key: "keyboard", Art: "keyboard", Title: T{"Wireless Keyboard (Arabic/English)", "لوحة مفاتيح لاسلكية (عربي/إنجليزي)"}, Body: T{"<p>Quiet low-profile keys with Arabic and English legends; pairs with three devices.</p>", "<p>مفاتيح هادئة منخفضة بحروف عربية وإنجليزية، تتصل بثلاثة أجهزة.</p>"},
				Type: computer, Vendor: "Raqmi", Price: 189, Options: []Option{{Name: optColour, Values: []Value{white, {T{"Graphite", "جرافيت"}, "#3a3c40"}}}}, Grams: 450, Warranty: y1},
			{Key: "mouse", Art: "mouse", Title: T{"Silent Wireless Mouse", "فأرة لاسلكية صامتة"}, Body: T{"<p>Silent clicks and a rechargeable battery that lasts months.</p>", "<p>نقرات صامتة وبطارية قابلة للشحن تدوم شهوراً.</p>"},
				Type: computer, Vendor: "Raqmi", Price: 85, Options: []Option{{Name: optColour, Values: []Value{green, black}}}, Grams: 90, Warranty: y1},
			{Key: "webcam", Art: "webcam", Color: "#2f3033", Title: T{"Full HD Webcam", "كاميرا ويب بدقة عالية"}, Body: T{"<p>1080p video with auto light correction and a privacy cover.</p>", "<p>فيديو 1080p مع تصحيح تلقائي للإضاءة وغطاء للخصوصية.</p>"},
				Type: computer, Vendor: "Raqmi", Price: 219, Grams: 160, Warranty: y1, Stock: stockOut},
			{Key: "ring-light", Art: "ringlight", Color: "#1f2023", Title: T{"Desk Ring Light", "إضاءة دائرية مكتبية"}, Body: T{"<p>Three colour temperatures and ten brightness levels for calls and content.</p>", "<p>ثلاث درجات للون وعشرة مستويات للسطوع للمكالمات وصناعة المحتوى.</p>"},
				Type: computer, Vendor: "Raqmi", Price: 139, Grams: 700, Warranty: y1},
			{Key: "smart-plug", Art: "plug", Color: "#eceae6", Title: T{"Wi-Fi Smart Plug", "قابس ذكي واي فاي"}, Body: T{"<p>Schedule lamps and appliances from your phone or by voice.</p>", "<p>جدول تشغيل المصابيح والأجهزة من هاتفك أو بالصوت.</p>"},
				Type: smart, Vendor: "Bayt", Price: 59, CompareAt: 79, Grams: 110, Warranty: y1, New: true},
			{Key: "controller", Art: "controller", Title: T{"Wireless Game Controller", "يد تحكم لاسلكية"}, Body: T{"<p>Works with PC, mobile and consoles; 40-hour battery.</p>", "<p>تعمل مع الحاسوب والجوال وأجهزة الألعاب؛ بطارية ٤٠ ساعة.</p>"},
				Type: gaming, Vendor: "Raqmi", Price: 249, Options: []Option{{Name: optColour, Values: []Value{black, white, blue}}}, Grams: 280, Warranty: y1},
		},
		Articles: []Article{
			{Title: T{"Which charger do I need?", "أي شاحن أحتاج؟"}, Art: "charger", Color: "#eceae6", Tags: []string{"guides"},
				Summary: T{"<p>Watts, ports and cables, simply explained.</p>", "<p>الواط والمنافذ والكابلات بشرح بسيط.</p>"},
				Body:    T{"<p>Phones charge fastest at 20–30W over USB-C; laptops need 45W or more. One 65W charger with two ports covers most desks.</p>", "<p>تشحن الهواتف بأسرع شكل بقدرة ٢٠ إلى ٣٠ واط عبر USB-C، وتحتاج الحواسيب المحمولة ٤٥ واط أو أكثر. شاحن واحد بقدرة ٦٥ واط بمنفذين يكفي معظم المكاتب.</p>"}},
			{Title: T{"Getting the best from noise cancelling", "أفضل استخدام لعزل الضوضاء"}, Art: "earbuds", Color: "#1f2023", Tags: []string{"audio"},
				Summary: T{"<p>Fit matters more than you think.</p>", "<p>الملاءمة أهم مما تظن.</p>"},
				Body:    T{"<p>Try every ear tip size: a good seal does half the work. Keep firmware up to date for the latest tuning.</p>", "<p>جرّب كل مقاسات الأطراف: الإحكام الجيد يقوم بنصف العمل. وحدّث البرنامج الثابت للحصول على أحدث ضبط.</p>"}},
			{Title: T{"A tidy desk in five minutes", "مكتب مرتب في خمس دقائق"}, Art: "keyboard", Color: "#eceae6", Tags: []string{"setup"},
				Summary: T{"<p>Small changes for a calmer workspace.</p>", "<p>تغييرات صغيرة لمساحة عمل أهدأ.</p>"},
				Body:    T{"<p>Go wireless where you can, raise your screen to eye level and give every cable one home.</p>", "<p>استخدم الأجهزة اللاسلكية قدر الإمكان، وارفع الشاشة إلى مستوى العين، وخصص مكاناً واحداً لكل كابل.</p>"}},
		},
		About: aboutText("well-made tech accessories, tested by us first,", "ملحقات تقنية متقنة نجربها بأنفسنا أولاً"),
		FAQ:   faqText,
	}
}
