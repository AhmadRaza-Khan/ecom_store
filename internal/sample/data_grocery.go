package sample

func grocery() Dataset {
	datesT, sweets, coffee := T{"Dates", "تمور"}, T{"Sweets", "حلويات"}, T{"Coffee & tea", "قهوة وشاي"}
	spices, pantry, dairy := T{"Spices", "بهارات"}, T{"Pantry", "مؤونة"}, T{"Dairy", "ألبان"}
	honey, kitchen := T{"Honey", "عسل"}, T{"Kitchen", "المطبخ"}
	weight := func(vs ...string) Option {
		o := Option{Name: T{"Weight", "الوزن"}}
		ar := map[string]string{"250 g": "٢٥٠ غ", "500 g": "٥٠٠ غ", "1 kg": "١ كغ", "100 g": "١٠٠ غ", "50 g": "٥٠ غ", "2 kg": "٢ كغ", "5 kg": "٥ كغ", "1 g": "١ غ", "5 g": "٥ غ"}
		for _, v := range vs {
			o.Values = append(o.Values, Value{Name: T{v, ar[v]}})
		}
		return o
	}
	p := func(key, art, color string, title, body, typ T, vendor string, price float64, grams int, opts ...Option) Product {
		return Product{Key: key, Art: art, Color: color, Title: title, Body: body, Type: typ, Vendor: vendor, Price: price, Grams: grams, Options: opts}
	}
	products := []Product{
		p("khalas-dates", "dates", "#7a3b1d", T{"Khalas Dates", "تمر خلاص"}, T{"<p>Soft, caramel-sweet Khalas from Al Ahsa, the Gulf's favourite with coffee.</p>", "<p>تمر خلاص طري بطعم الكراميل من الأحساء، المفضل في الخليج مع القهوة.</p>"}, datesT, "Nakheel", 35, 1000, weight("500 g", "1 kg")),
		p("sukkari-dates", "dates", "#a5652b", T{"Sukkari Dates", "تمر سكري"}, T{"<p>Golden, melt-in-the-mouth Sukkari from Qassim.</p>", "<p>تمر سكري ذهبي يذوب في الفم من القصيم.</p>"}, datesT, "Nakheel", 45, 1000, weight("500 g", "1 kg")),
		p("medjool-dates", "dates", "#4a2414", T{"Medjool Dates (Large)", "تمر مجدول كبير"}, T{"<p>Big, juicy Medjool, perfect for stuffing with nuts.</p>", "<p>تمر مجدول كبير وطري، مثالي للحشو بالمكسرات.</p>"}, datesT, "Nakheel", 65, 1000, weight("500 g", "1 kg")),
		p("stuffed-dates", "giftbox", "#4a2414", T{"Almond-Stuffed Dates Gift Box", "علبة هدايا تمر محشي باللوز"}, T{"<p>Hand-filled dates with roasted almonds, in a gift box of 24.</p>", "<p>تمر محشو يدوياً باللوز المحمص في علبة هدايا من ٢٤ حبة.</p>"}, sweets, "Nakheel", 95, 600),
		p("pistachio-maamoul", "box", "#2f5d50", T{"Pistachio Maamoul", "معمول بالفستق"}, T{"<p>Buttery semolina cookies filled with pistachio, baked fresh weekly.</p>", "<p>كعك سميد بالزبدة محشو بالفستق، يُخبز طازجاً كل أسبوع.</p>"}, sweets, "Bait Al Halwa", 59, 500),
		p("date-maamoul", "box", "#7a3b1d", T{"Date Maamoul", "معمول بالتمر"}, T{"<p>Classic maamoul with a soft date filling.</p>", "<p>معمول تقليدي بحشوة التمر الطرية.</p>"}, sweets, "Bait Al Halwa", 45, 500),
		p("camel-chocolate", "bar", "#5a3a26", T{"Camel Milk Chocolate", "شوكولاتة حليب النوق"}, T{"<p>Smooth milk chocolate made with camel milk. 70 g bar.</p>", "<p>شوكولاتة ناعمة مصنوعة من حليب النوق. لوح ٧٠ غ.</p>"}, sweets, "Bait Al Halwa", 22, 70),
		p("arabic-coffee", "pouch", "#c8a27a", T{"Arabic Coffee with Cardamom", "قهوة عربية بالهيل"}, T{"<p>Lightly roasted beans ground with cardamom and saffron, ready for the dallah.</p>", "<p>بن محمص بخفة ومطحون مع الهيل والزعفران، جاهز للدلة.</p>"}, coffee, "Dallah", 49, 250, weight("250 g", "500 g")),
		p("specialty-beans", "pouch", "#1c1a19", T{"Specialty Coffee Beans", "بن مختص"}, T{"<p>Ethiopian single origin with notes of berry and jasmine.</p>", "<p>بن إثيوبي أحادي المصدر بنكهات التوت والياسمين.</p>"}, coffee, "Dallah", 69, 250),
		p("karak-tea", "tin", "#9a4d2e", T{"Karak Tea Mix", "خلطة شاي كرك"}, T{"<p>Strong black tea with cardamom, ginger and saffron for the perfect karak.</p>", "<p>شاي أسود قوي مع الهيل والزنجبيل والزعفران لكرك مثالي.</p>"}, coffee, "Dallah", 29, 250),
		p("saffron", "jar", "#b3202f", T{"Saffron Threads", "زعفران"}, T{"<p>Grade-one saffron threads: a pinch colours a whole pot of rice.</p>", "<p>زعفران من الدرجة الأولى: رشة واحدة تلوّن قدر الأرز كله.</p>"}, spices, "Souq Spices", 55, 20, weight("1 g", "5 g")),
		p("cardamom", "jar", "#7d9a86", T{"Green Cardamom", "هيل أخضر"}, T{"<p>Plump, aromatic green cardamom pods.</p>", "<p>حبوب هيل أخضر ممتلئة وعطرية.</p>"}, spices, "Souq Spices", 39, 100, weight("100 g", "250 g")),
		p("bezar", "jar", "#9a4d2e", T{"Bezar Spice Blend", "بهارات البزار"}, T{"<p>The Emirati house blend for machboos and stews.</p>", "<p>خلطة البهارات الإماراتية للمجبوس واليخنات.</p>"}, spices, "Souq Spices", 25, 200),
		p("zaatar", "jar", "#6b6b3a", T{"Za'atar", "زعتر"}, T{"<p>Wild thyme, sumac and toasted sesame. Breakfast with olive oil.</p>", "<p>زعتر بري مع السماق والسمسم المحمص. فطور مع زيت الزيتون.</p>"}, spices, "Souq Spices", 19, 250),
		p("sidr-honey", "jar", "#c79a3e", T{"Sidr Honey", "عسل سدر"}, T{"<p>Rich, prized Sidr honey from Yemen's Do'an valley.</p>", "<p>عسل سدر غني وثمين من وادي دوعن.</p>"}, honey, "Nahla", 189, 500, weight("250 g", "500 g")),
		p("samar-honey", "jar", "#7a4a1f", T{"Samar Honey", "عسل سمر"}, T{"<p>Dark, bold honey from the samar acacia.</p>", "<p>عسل داكن وقوي من شجر السمر.</p>"}, honey, "Nahla", 129, 500),
		p("olive-oil", "bottle", "#6b6b3a", T{"Extra Virgin Olive Oil", "زيت زيتون بكر ممتاز"}, T{"<p>Cold-pressed from the first harvest. 1 litre.</p>", "<p>معصور على البارد من القطفة الأولى. ١ لتر.</p>"}, pantry, "Zaytoun", 59, 1000),
		p("basmati-rice", "sack", "#e9e1d6", T{"Aged Basmati Rice", "أرز بسمتي معتق"}, T{"<p>Extra-long grains, aged two years for fluffy machboos.</p>", "<p>حبوب طويلة جداً، معتقة لعامين لمجبوس هش.</p>"}, pantry, "Al Hasad", 45, 5000, weight("2 kg", "5 kg")),
		p("tahini", "jar", "#cdb48e", T{"Tahini", "طحينة"}, T{"<p>Smooth stone-ground sesame paste.</p>", "<p>طحينة سمسم ناعمة مطحونة بالحجر.</p>"}, pantry, "Zaytoun", 25, 450),
		p("red-lentils", "sack", "#c4572e", T{"Red Lentils", "عدس أحمر"}, T{"<p>Quick-cooking split red lentils for shorba.</p>", "<p>عدس أحمر مجروش سريع الطهي للشوربة.</p>"}, pantry, "Al Hasad", 15, 1000),
		p("chickpeas", "sack", "#d8c3a5", T{"Chickpeas", "حمص حب"}, T{"<p>Large chickpeas for hummus and harees.</p>", "<p>حمص حب كبير للحمص المطحون والهريس.</p>"}, pantry, "Al Hasad", 14, 1000),
		p("rose-water", "bottle", "#d39aa0", T{"Rose Water", "ماء ورد"}, T{"<p>Distilled rose water for desserts and Arabic coffee.</p>", "<p>ماء ورد مقطر للحلويات والقهوة العربية.</p>"}, pantry, "Zaytoun", 18, 300),
		p("ghee", "jar", "#e8c25a", T{"Pure Cow Ghee", "سمن بقري صافي"}, T{"<p>Slow-clarified butter with a nutty aroma.</p>", "<p>زبدة مصفاة على نار هادئة برائحة جوزية.</p>"}, pantry, "Al Hasad", 49, 800),
		p("halloumi", "cheese", "#efe6cf", T{"Halloumi Cheese", "جبنة حلوم"}, T{"<p>Squeaky, grill-ready halloumi. Keep refrigerated.</p>", "<p>جبنة حلوم جاهزة للشوي. تحفظ مبردة.</p>"}, dairy, "Mazraa", 24, 250),
		p("labneh", "jar", "#f2efe6", T{"Labneh", "لبنة"}, T{"<p>Thick, tangy strained yoghurt. Keep refrigerated.</p>", "<p>لبنة كثيفة ومنعشة. تحفظ مبردة.</p>"}, dairy, "Mazraa", 16, 400),
		p("camel-milk", "bottle", "#f4f2ec", T{"Fresh Camel Milk", "حليب نوق طازج"}, T{"<p>Fresh pasteurised camel milk from local farms. 1 litre.</p>", "<p>حليب نوق طازج مبستر من مزارع محلية. ١ لتر.</p>"}, dairy, "Mazraa", 19, 1000),
		p("luqaimat-mix", "box", "#c79a3e", T{"Luqaimat Mix", "خلطة لقيمات"}, T{"<p>Everything for golden luqaimat; just add water and date syrup.</p>", "<p>كل ما تحتاجه للقيمات ذهبية؛ أضف الماء ودبس التمر فقط.</p>"}, sweets, "Bait Al Halwa", 19, 500),
		p("date-syrup", "bottle", "#4a2414", T{"Date Syrup (Dibs)", "دبس التمر"}, T{"<p>Pure date syrup, no added sugar.</p>", "<p>دبس تمر خالص بدون سكر مضاف.</p>"}, sweets, "Nakheel", 25, 450),
		p("mixed-nuts", "jar", "#a5652b", T{"Roasted Mixed Nuts", "مكسرات مشكلة محمصة"}, T{"<p>Cashews, almonds and pistachios, lightly salted.</p>", "<p>كاجو ولوز وفستق مملحة بخفة.</p>"}, pantry, "Al Hasad", 75, 500),
		p("green-tea", "tin", "#7d9a86", T{"Mint Green Tea", "شاي أخضر بالنعناع"}, T{"<p>Gunpowder green tea with dried mint. 100 g.</p>", "<p>شاي أخضر مع النعناع المجفف. ١٠٠ غ.</p>"}, coffee, "Dallah", 22, 100),
		// Made to order (home kitchens, bakeries; the Sufra theme's menu).
		p("kunafa-tray", "tray", "#e08a2e", T{"Kunafa Tray", "صينية كنافة"}, T{"<p>Crisp kataifi over soft cheese, finished with orange-blossom syrup and pistachio. Serves six; order a day ahead.</p>", "<p>كنافة مقرمشة فوق جبنة طرية، مع قطر بماء الزهر والفستق. تكفي ستة أشخاص؛ اطلبها قبلها بيوم.</p>"}, kitchen, "Bait Al Halwa", 120, 1500),
		p("saffron-cake", "cake", "#e7b04a", T{"Saffron & Cardamom Cake", "كيكة الزعفران والهيل"}, T{"<p>Soft sponge with saffron milk and cardamom cream, topped with pistachio. Serves eight.</p>", "<p>كيك إسفنجي طري بحليب الزعفران وكريمة الهيل، مزيّن بالفستق. تكفي ثمانية أشخاص.</p>"}, kitchen, "Bait Al Halwa", 140, 1200,
			Option{Name: T{"Flavour", "النكهة"}, Values: []Value{{Name: T{"Saffron", "زعفران"}}, {Name: T{"Pistachio", "فستق"}}}}),
		p("fresh-luqaimat", "box", "#d89a3a", T{"Fresh Luqaimat (20 pieces)", "لقيمات طازجة (٢٠ حبة)"}, T{"<p>Golden dumplings fried to order and drizzled with date syrup and sesame.</p>", "<p>لقيمات ذهبية تُقلى عند الطلب مع دبس التمر والسمسم.</p>"}, kitchen, "Bait Al Halwa", 25, 400),
		p("karak-pastries", "giftbox", "#9a4d2e", T{"Karak & Pastries for Two", "كرك ومعجنات لشخصين"}, T{"<p>Two cups of karak with a box of zaatar and cheese fatayer, packed hot.</p>", "<p>كوبان من الكرك مع علبة فطائر بالزعتر والجبنة، تصل ساخنة.</p>"}, kitchen, "Dallah", 45, 800),
	}
	// Dietary labels (diet:* tags, shown by the Sufra theme).
	diet := map[string][]string{
		"khalas-dates": {"diet:vegan", "diet:gluten-free"}, "sukkari-dates": {"diet:vegan", "diet:gluten-free"},
		"medjool-dates": {"diet:vegan", "diet:gluten-free"}, "stuffed-dates": {"diet:vegan", "diet:contains-nuts"},
		"pistachio-maamoul": {"diet:vegetarian", "diet:contains-nuts"}, "date-maamoul": {"diet:vegetarian"},
		"bezar": {"diet:vegan", "diet:spicy"}, "sidr-honey": {"diet:gluten-free"}, "samar-honey": {"diet:gluten-free"},
		"olive-oil": {"diet:vegan", "diet:gluten-free"}, "mixed-nuts": {"diet:vegan", "diet:contains-nuts"},
		"halloumi": {"diet:vegetarian", "diet:gluten-free"}, "labneh": {"diet:vegetarian", "diet:gluten-free"},
		"kunafa-tray": {"diet:vegetarian", "diet:contains-nuts"}, "saffron-cake": {"diet:vegetarian", "diet:contains-nuts"},
		"fresh-luqaimat": {"diet:vegetarian"}, "karak-pastries": {"diet:vegetarian"},
	}
	for i := range products {
		switch products[i].Key {
		case "khalas-dates", "stuffed-dates", "sidr-honey":
			products[i].Tags = []string{"bestseller", "gift"}
		case "saffron", "specialty-beans":
			products[i].Stock = stockLow
		case "camel-milk":
			products[i].Stock = stockOut
		case "medjool-dates", "arabic-coffee":
			products[i].Stock = stockMixed
		}
		products[i].Tags = append(products[i].Tags, diet[products[i].Key]...)
		switch products[i].Type.EN {
		case "Kitchen":
			products[i].Collections = []string{"kitchen"}
		case "Dates", "Sweets":
			products[i].Collections = []string{"dates-sweets"}
		case "Coffee & tea":
			products[i].Collections = []string{"coffee-tea"}
		default:
			products[i].Collections = []string{"pantry"}
		}
		if i%5 == 0 {
			products[i].New = true
		}
	}
	products[4].CompareAt, products[15].CompareAt = 69, 149
	return Dataset{
		Industry: "grocery", Name: T{"Grocery", "بقالة"}, BlogTitle: T{"Recipes", "وصفات"}, FreeShipQAR: 150, Shipping: 15,
		Collections: []Collection{
			{Key: "kitchen", Title: T{"From our kitchen", "من مطبخنا"}, Body: T{"<p>Trays, cakes and treats made to order.</p>", "<p>صوانٍ وكيك وحلويات تُحضَّر حسب الطلب.</p>"}, Art: "tray", Color: "#e08a2e"},
			{Key: "dates-sweets", Title: T{"Dates & sweets", "تمور وحلويات"}, Body: T{"<p>From the palm to your majlis.</p>", "<p>من النخلة إلى مجلسك.</p>"}, Art: "dates", Color: "#7a3b1d"},
			{Key: "pantry", Title: T{"Pantry", "المؤونة"}, Body: T{"<p>Everyday essentials, well chosen.</p>", "<p>أساسيات يومية مختارة بعناية.</p>"}, Art: "sack", Color: "#e9e1d6"},
			{Key: "coffee-tea", Title: T{"Coffee & tea", "قهوة وشاي"}, Body: T{"<p>For the dallah, the kettle and the karak pot.</p>", "<p>للدلة والإبريق وقدر الكرك.</p>"}, Art: "pouch", Color: "#c8a27a"},
			{Key: "under-50", Title: T{"Under 50", "أقل من ٥٠"}, Body: T{"<p>Little treats.</p>", "<p>متع صغيرة.</p>"}, Art: "bar", Color: "#5a3a26", UnderQAR: 50},
		},
		Products: products,
		Articles: []Article{
			{Title: T{"Five-minute karak", "كرك في خمس دقائق"}, Art: "tin", Color: "#9a4d2e", Tags: []string{"recipes"},
				Summary: T{"<p>The café favourite at home.</p>", "<p>المفضل في المقاهي، في بيتك.</p>"},
				Body:    T{"<p>Boil a cup of water with two spoons of karak mix for three minutes, add a cup of evaporated milk and sugar to taste, then simmer until it rises.</p>", "<p>اغلِ كوب ماء مع ملعقتين من خلطة الكرك ثلاث دقائق، ثم أضف كوب حليب مبخر وسكراً حسب الرغبة، واتركه على نار هادئة حتى يفور.</p>"}},
			{Title: T{"How to store dates", "كيف تحفظ التمور"}, Art: "dates", Color: "#a5652b", Tags: []string{"tips"},
				Summary: T{"<p>Keep them soft for months.</p>", "<p>حافظ على طراوتها لأشهر.</p>"},
				Body:    T{"<p>Keep dates in an airtight container in the fridge for up to six months, or freeze them for a year.</p>", "<p>احفظ التمور في وعاء محكم في الثلاجة حتى ستة أشهر، أو جمدها لمدة سنة.</p>"}},
			{Title: T{"Luqaimat for Ramadan", "لقيمات لرمضان"}, Art: "box", Color: "#c79a3e", Tags: []string{"recipes"},
				Summary: T{"<p>Crisp outside, soft inside.</p>", "<p>مقرمشة من الخارج وطرية من الداخل.</p>"},
				Body:    T{"<p>Mix the batter, rest it for an hour, drop small spoonfuls into hot oil and finish with warm date syrup and sesame.</p>", "<p>اخلط العجينة واتركها ساعة، ثم أسقط ملاعق صغيرة في الزيت الحار، وزينها بدبس التمر الدافئ والسمسم.</p>"}},
		},
		About: aboutText("the pantry staples and sweets of the Gulf", "أساسيات المطبخ والحلويات الخليجية"),
		FAQ:   faqText,
	}
}
