package sample

func beauty() Dataset {
	fragrance, incense, skincare := T{"Fragrance", "عطور"}, T{"Incense", "بخور"}, T{"Skincare", "العناية بالبشرة"}
	body, hair, makeup := T{"Body care", "العناية بالجسم"}, T{"Hair care", "العناية بالشعر"}, T{"Makeup", "مكياج"}
	gifts := T{"Gift sets", "أطقم هدايا"}
	volume := func(vs ...string) Option {
		o := Option{Name: T{"Size", "الحجم"}}
		ar := map[string]string{"30 ml": "٣٠ مل", "50 ml": "٥٠ مل", "100 ml": "١٠٠ مل", "3 ml": "٣ مل", "6 ml": "٦ مل", "12 ml": "١٢ مل"}
		for _, v := range vs {
			o.Values = append(o.Values, Value{Name: T{v, ar[v]}})
		}
		return o
	}
	p := func(key, art, color string, title, body, typ T, vendor string, price float64, grams int, cols []string, opts ...Option) Product {
		return Product{Key: key, Art: art, Color: color, Title: title, Body: body, Type: typ, Vendor: vendor, Price: price, Grams: grams,
			Collections: cols, Options: opts}
	}
	frag, skin, gift := []string{"fragrance"}, []string{"skincare"}, []string{"gift-sets"}
	products := []Product{
		p("cambodi-oud-oil", "attar", "#4a2414", T{"Cambodi Oud Oil", "دهن عود كمبودي"}, T{"<p>Aged Cambodian oud oil: deep, sweet and long-lasting.</p>", "<p>دهن عود كمبودي معتق: عميق وحلو ويدوم طويلاً.</p>"}, fragrance, "Bait Al Oud", 850, 50, frag, volume("3 ml", "6 ml", "12 ml")),
		p("musk-tahara", "attar", "#f2efe6", T{"Musk Tahara", "مسك الطهارة"}, T{"<p>Soft white musk, gentle enough for every day.</p>", "<p>مسك أبيض ناعم ولطيف للاستخدام اليومي.</p>"}, fragrance, "Bait Al Oud", 45, 30, frag),
		p("amber-oud-edp", "perfume", "#7a3b1d", T{"Amber Oud Eau de Parfum", "عطر عنبر وعود"}, T{"<p>Warm amber and oud with a touch of vanilla.</p>", "<p>عنبر دافئ وعود مع لمسة من الفانيليا.</p>"}, fragrance, "Bait Al Oud", 320, 400, frag, volume("50 ml", "100 ml")),
		p("rose-musk-edp", "perfume", "#d39aa0", T{"Rose Musk Eau de Parfum", "عطر مسك الورد"}, T{"<p>Fresh Taif rose over a clean musk base.</p>", "<p>ورد طائفي منعش على قاعدة من المسك النقي.</p>"}, fragrance, "Bait Al Oud", 260, 400, frag, volume("50 ml", "100 ml")),
		p("bakhoor-classic", "box", "#6d1f2c", T{"Classic Bakhoor", "بخور كلاسيكي"}, T{"<p>Oud chips soaked in rich oils, for the majlis and guests.</p>", "<p>رقائق عود مشبعة بالزيوت الغنية، للمجلس والضيوف.</p>"}, incense, "Mabkhara", 75, 80, []string{"fragrance"}),
		p("bakhoor-floral", "box", "#9c6b7e", T{"Floral Bakhoor", "بخور زهري"}, T{"<p>A lighter bakhoor with rose and jasmine.</p>", "<p>بخور أخف مع الورد والياسمين.</p>"}, incense, "Mabkhara", 65, 80, []string{"fragrance"}),
		p("mabkhara", "burner", "#1c1a19", T{"Electric Mabkhara", "مبخرة كهربائية"}, T{"<p>Rechargeable incense burner with a gold-tone finish.</p>", "<p>مبخرة قابلة للشحن بلمسة ذهبية.</p>"}, incense, "Mabkhara", 149, 450, nil),
		p("rose-face-mist", "spray", "#e7b9c0", T{"Rose Face Mist", "رذاذ الورد للوجه"}, T{"<p>Pure rose water to refresh and set makeup.</p>", "<p>ماء ورد نقي للانتعاش وتثبيت المكياج.</p>"}, skincare, "Warda", 59, 150, skin),
		p("vitamin-c-serum", "dropper", "#e8a33d", T{"Vitamin C Serum", "سيروم فيتامين سي"}, T{"<p>15% vitamin C for brighter, even skin.</p>", "<p>فيتامين سي بتركيز ١٥٪ لبشرة أكثر إشراقاً وتوحداً.</p>"}, skincare, "Warda", 119, 80, skin),
		p("argan-oil", "dropper", "#c79a3e", T{"Pure Argan Oil", "زيت الأرغان النقي"}, T{"<p>Cold-pressed Moroccan argan for face, hair and nails.</p>", "<p>زيت أرغان مغربي معصور على البارد للوجه والشعر والأظافر.</p>"}, skincare, "Warda", 89, 80, skin),
		p("night-cream", "cream", "#d8c3a5", T{"Camel Milk Night Cream", "كريم ليلي بحليب النوق"}, T{"<p>Rich overnight cream with camel milk and shea butter.</p>", "<p>كريم ليلي غني بحليب النوق وزبدة الشيا.</p>"}, skincare, "Warda", 139, 120, skin),
		p("sunscreen", "tube", "#f2c14e", T{"Daily Sunscreen SPF 50", "واقي شمس يومي SPF 50"}, T{"<p>Light, invisible protection for desert sun.</p>", "<p>حماية خفيفة وغير مرئية من شمس الصحراء.</p>"}, skincare, "Warda", 79, 90, skin),
		p("lip-balm", "balm", "#b0405a", T{"Rose Lip Balm", "مرطب شفاه بالورد"}, T{"<p>Nourishing balm with a sheer rose tint.</p>", "<p>مرطب مغذٍ بلون وردي شفاف.</p>"}, makeup, "Warda", 29, 20, nil),
		p("kohl", "balm", "#1c1a19", T{"Traditional Kohl", "كحل تقليدي"}, T{"<p>Deep black kohl that stays put all day.</p>", "<p>كحل أسود عميق يثبت طوال اليوم.</p>"}, makeup, "Warda", 39, 20, nil),
		p("body-lotion", "tube", "#c8a27a", T{"Oud Body Lotion", "لوشن الجسم بالعود"}, T{"<p>Silky lotion with a soft oud scent.</p>", "<p>لوشن حريري برائحة عود ناعمة.</p>"}, body, "Bait Al Oud", 69, 250, nil),
		p("nabulsi-soap", "soap", "#7d9a86", T{"Nabulsi Olive Oil Soap", "صابون نابلسي بزيت الزيتون"}, T{"<p>Traditional olive oil soap, gentle on all skin types.</p>", "<p>صابون تقليدي بزيت الزيتون، لطيف على جميع أنواع البشرة.</p>"}, body, "Warda", 25, 150, nil),
		p("hair-oil", "bottle", "#6b6b3a", T{"Black Seed Hair Oil", "زيت الحبة السوداء للشعر"}, T{"<p>Black seed and rosemary oil for stronger hair.</p>", "<p>زيت الحبة السوداء وإكليل الجبل لشعر أقوى.</p>"}, hair, "Warda", 55, 120, nil),
		p("henna", "pouch", "#6e8a3a", T{"Natural Henna Powder", "حناء طبيعية"}, T{"<p>Finely sifted henna for hair and hands.</p>", "<p>حناء منخولة بنعومة للشعر واليدين.</p>"}, hair, "Warda", 19, 100, nil),
		p("bath-salts", "jar", "#a7c4c2", T{"Dead Sea Bath Salts", "أملاح البحر الميت"}, T{"<p>Mineral-rich salts with eucalyptus.</p>", "<p>أملاح غنية بالمعادن مع الأوكالبتوس.</p>"}, body, "Warda", 49, 500, nil),
		p("oud-gift-set", "giftbox", "#1c1a19", T{"Oud Discovery Gift Set", "طقم هدايا العود"}, T{"<p>Oud oil, bakhoor and a mini perfume in a keepsake box.</p>", "<p>دهن عود وبخور وعطر صغير في علبة تذكارية.</p>"}, gifts, "Bait Al Oud", 399, 600, gift),
	}
	notes := map[string][3]T{
		"cambodi-oud-oil": {{"Saffron, pink pepper", "زعفران، فلفل وردي"}, {"Cambodian oud, rose", "عود كمبودي، ورد"}, {"Amber, sandalwood", "عنبر، صندل"}},
		"musk-tahara":     {{"Bergamot", "برغموت"}, {"White musk, lily", "مسك أبيض، زنبق"}, {"Soft woods", "أخشاب ناعمة"}},
		"amber-oud-edp":   {{"Cardamom, orange", "هيل، برتقال"}, {"Oud, labdanum", "عود، لادن"}, {"Amber, vanilla", "عنبر، فانيليا"}},
		"rose-musk-edp":   {{"Lychee, bergamot", "ليتشي، برغموت"}, {"Taif rose, peony", "ورد طائفي، فاوانيا"}, {"Clean musk, cedar", "مسك نقي، أرز"}},
		"bakhoor-classic": {{"Saffron", "زعفران"}, {"Oud chips, rose oil", "رقائق عود، دهن ورد"}, {"Amber, musk", "عنبر، مسك"}},
		"bakhoor-floral":  {{"Neroli", "نيرولي"}, {"Rose, jasmine", "ورد، ياسمين"}, {"Light musk", "مسك خفيف"}},
		"oud-gift-set":    {{"Saffron", "زعفران"}, {"Oud, rose", "عود، ورد"}, {"Amber, musk", "عنبر، مسك"}},
		"body-lotion":     {{"Bergamot", "برغموت"}, {"Soft oud", "عود ناعم"}, {"Musk", "مسك"}},
	}
	for i := range products {
		products[i].Notes = notes[products[i].Key]
		switch products[i].Key {
		case "cambodi-oud-oil", "oud-gift-set", "musk-tahara":
			products[i].Tags = []string{"bestseller", "gift"}
		case "vitamin-c-serum":
			products[i].Stock = stockLow
		case "kohl":
			products[i].Stock = stockOut
		case "amber-oud-edp":
			products[i].Stock = stockMixed
		}
		if i%4 == 1 {
			products[i].New = true
		}
	}
	products[2].CompareAt, products[7].CompareAt, products[19].CompareAt = 380, 69, 459
	return Dataset{
		Industry: "beauty", Name: T{"Beauty", "تجميل"}, BlogTitle: T{"Beauty notes", "ملاحظات الجمال"}, FreeShipQAR: 200, Shipping: 20,
		Collections: []Collection{
			{Key: "fragrance", Title: T{"Fragrance", "العطور"}, Body: T{"<p>Oud, musk, attar and bakhoor.</p>", "<p>عود ومسك ودهن وبخور.</p>"}, Art: "perfume", Color: "#7a3b1d"},
			{Key: "skincare", Title: T{"Skincare", "العناية بالبشرة"}, Body: T{"<p>Gentle care for desert skin.</p>", "<p>عناية لطيفة لبشرة الصحراء.</p>"}, Art: "dropper", Color: "#e8a33d"},
			{Key: "gift-sets", Title: T{"Gift sets", "أطقم الهدايا"}, Body: T{"<p>Wrapped and ready to give.</p>", "<p>مغلفة وجاهزة للإهداء.</p>"}, Art: "giftbox", Color: "#1c1a19"},
			{Key: "under-100", Title: T{"Under 100", "أقل من ١٠٠"}, Body: T{"<p>Everyday favourites.</p>", "<p>مفضلات يومية.</p>"}, Art: "balm", Color: "#b0405a", UnderQAR: 100},
		},
		Products: products,
		Articles: []Article{
			{Title: T{"How to layer oud and musk", "كيف تمزج العود والمسك"}, Art: "attar", Color: "#4a2414", Tags: []string{"fragrance"},
				Summary: T{"<p>The Gulf's art of scent layering.</p>", "<p>فن مزج العطور الخليجي.</p>"},
				Body:    T{"<p>Start with bakhoor on clothes, add a drop of oud oil on the wrists and finish with a light musk so the scent opens softly.</p>", "<p>ابدأ بالبخور على الملابس، ثم قطرة من دهن العود على المعصمين، واختم بمسك خفيف ليتفتح العطر بلطف.</p>"}},
			{Title: T{"A simple summer skincare routine", "روتين بسيط للعناية بالبشرة صيفاً"}, Art: "tube", Color: "#f2c14e", Tags: []string{"skincare"},
				Summary: T{"<p>Three steps for hot days.</p>", "<p>ثلاث خطوات للأيام الحارة.</p>"},
				Body:    T{"<p>Cleanse gently, use vitamin C in the morning and never skip sunscreen, even indoors.</p>", "<p>نظف بلطف، واستخدم فيتامين سي صباحاً، ولا تتخل عن واقي الشمس حتى في الداخل.</p>"}},
			{Title: T{"Choosing bakhoor for your home", "اختيار البخور لبيتك"}, Art: "burner", Color: "#1c1a19", Tags: []string{"home"},
				Summary: T{"<p>Rich for guests, light for every day.</p>", "<p>غني للضيوف وخفيف للاستخدام اليومي.</p>"},
				Body:    T{"<p>Keep a rich oud bakhoor for the majlis and a lighter floral one for bedrooms. Use an electric mabkhara for a steady, smoke-light burn.</p>", "<p>خصص بخوراً غنياً بالعود للمجلس وآخر زهرياً أخف لغرف النوم، واستخدم مبخرة كهربائية لاحتراق ثابت ودخان أقل.</p>"}},
		},
		About: aboutText("oud, fragrance and skincare rooted in Gulf tradition", "العود والعطور والعناية المستوحاة من تراث الخليج"),
		FAQ:   faqText,
	}
}
