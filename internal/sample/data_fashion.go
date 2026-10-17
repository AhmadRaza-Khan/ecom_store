package sample

// Colours shared by the fashion and beauty sets.
var (
	cBlack    = Value{T{"Black", "أسود"}, "#1c1a19"}
	cNavy     = Value{T{"Navy", "كحلي"}, "#1f2f4f"}
	cBeige    = Value{T{"Beige", "بيج"}, "#d8c3a5"}
	cOlive    = Value{T{"Olive", "زيتي"}, "#6b6b3a"}
	cMauve    = Value{T{"Mauve", "موف"}, "#9c6b7e"}
	cWhite    = Value{T{"White", "أبيض"}, "#f4f2ec"}
	cCream    = Value{T{"Cream", "كريمي"}, "#ece2cc"}
	cGrey     = Value{T{"Grey", "رمادي"}, "#8b8d90"}
	cCamel    = Value{T{"Camel", "جملي"}, "#b5835a"}
	cBrown    = Value{T{"Brown", "بني"}, "#6e4a32"}
	cBurgundy = Value{T{"Burgundy", "عنابي"}, "#6d1f2c"}
	cEmerald  = Value{T{"Emerald", "زمردي"}, "#1f5e4a"}
	cSand     = Value{T{"Sand", "رملي"}, "#cdb48e"}
	cRose     = Value{T{"Rose", "وردي"}, "#d39aa0"}
	cGold     = Value{T{"Gold", "ذهبي"}, "#c79a3e"}
)

var (
	optColour = T{"Colour", "اللون"}
	optSize   = T{"Size", "المقاس"}
)

func colours(vs ...Value) Option { return Option{Name: optColour, Values: vs} }

func sizes(list ...string) Option {
	o := Option{Name: optSize}
	for _, s := range list {
		o.Values = append(o.Values, Value{Name: T{s, s}})
	}
	return o
}

func fashion() Dataset {
	abaya, kandora := T{"Abaya", "عباية"}, T{"Kandora", "كندورة"}
	scarves, shoes := T{"Scarves", "أوشحة وشيلات"}, T{"Shoes", "أحذية"}
	bags, perfume, acc := T{"Bags", "حقائب"}, T{"Perfume", "عطور"}, T{"Accessories", "إكسسوارات"}
	abayaSizes := sizes("52", "54", "56", "58")
	return Dataset{
		Industry: "fashion", Name: T{"Fashion", "أزياء"}, BlogTitle: T{"Journal", "المدونة"}, FreeShipQAR: 300, Shipping: 25,
		Collections: []Collection{
			{Key: "new-arrivals", Title: T{"New arrivals", "وصل حديثاً"}, Body: T{"<p>The latest pieces, just landed.</p>", "<p>أحدث القطع، وصلت للتو.</p>"}, Art: "abaya", Color: "#9c6b7e"},
			{Key: "abayas", Title: T{"Abayas", "عبايات"}, Body: T{"<p>Everyday and occasion abayas in soft, breathable fabrics.</p>", "<p>عبايات يومية وللمناسبات بأقمشة ناعمة ومريحة.</p>"}, Art: "abaya", Color: "#1c1a19"},
			{Key: "accessories", Title: T{"Accessories", "إكسسوارات"}, Body: T{"<p>Bags, scarves and finishing touches.</p>", "<p>حقائب وشيلات ولمسات أخيرة.</p>"}, Art: "tote", Color: "#b5835a"},
			{Key: "under-200", Title: T{"Under 200", "أقل من ٢٠٠"}, Body: T{"<p>Favourites at gentle prices.</p>", "<p>قطع مفضلة بأسعار لطيفة.</p>"}, Art: "scarf", Color: "#d39aa0", UnderQAR: 200},
		},
		Products: []Product{
			{Key: "classic-abaya", Art: "abaya", Title: T{"Classic Black Abaya", "عباية سوداء كلاسيكية"},
				Body: T{"<p>A timeless closed abaya in Nida fabric that drapes beautifully and keeps its shape all day.</p>", "<p>عباية مغلقة خالدة من قماش الندى، تنسدل بانسيابية وتحافظ على شكلها طوال اليوم.</p>"},
				Type: abaya, Vendor: "Layali", Price: 349, Options: []Option{colours(cBlack), abayaSizes}, Tags: []string{"bestseller", "nida"}, Grams: 700, Collections: []string{"abayas"}},
			{Key: "embroidered-abaya", Art: "abaya", Title: T{"Embroidered Open Abaya", "عباية مفتوحة مطرزة"},
				Body: T{"<p>An open-front abaya with hand-finished embroidery along the sleeves and placket.</p>", "<p>عباية مفتوحة بتطريز يدوي على الأكمام وحافة الأمام.</p>"},
				Type: abaya, Vendor: "Layali", Price: 549, CompareAt: 649, Options: []Option{colours(cBlack, cNavy), abayaSizes}, Tags: []string{"occasion", "embroidered"}, Grams: 800, Collections: []string{"abayas"}, New: true},
			{Key: "linen-abaya", Art: "abaya", Title: T{"Linen Summer Abaya", "عباية كتان صيفية"},
				Body: T{"<p>Lightweight linen blend for warm days, with a relaxed cut and side pockets.</p>", "<p>مزيج كتان خفيف للأيام الحارة، بقصة مريحة وجيوب جانبية.</p>"},
				Type: abaya, Vendor: "Sahra", Price: 389, Options: []Option{colours(cBeige, cOlive), abayaSizes}, Tags: []string{"linen", "summer"}, Grams: 600, Collections: []string{"abayas"}, New: true},
			{Key: "kimono-abaya", Art: "abaya", Title: T{"Kimono Abaya", "عباية كيمونو"},
				Body: T{"<p>A wide-sleeve kimono silhouette in crepe, finished with a matching belt.</p>", "<p>قصة كيمونو بأكمام واسعة من الكريب، مع حزام مطابق.</p>"},
				Type: abaya, Vendor: "Sahra", Price: 429, Options: []Option{colours(cMauve, cBlack), abayaSizes}, Tags: []string{"crepe"}, Grams: 750, Collections: []string{"abayas"}, Stock: stockMixed},
			{Key: "everyday-abaya", Art: "abaya", Title: T{"Everyday Crepe Abaya", "عباية كريب يومية"},
				Body: T{"<p>Easy-care crepe that resists creasing: the one you reach for every morning.</p>", "<p>كريب سهل العناية لا يتجعد، العباية التي تختارينها كل صباح.</p>"},
				Type: abaya, Vendor: "Layali", Price: 279, Options: []Option{colours(cBlack, cGrey), abayaSizes}, Tags: []string{"crepe", "everyday"}, Grams: 650, Collections: []string{"abayas"}, Stock: stockLow},
			{Key: "white-kandora", Art: "kandora", Title: T{"Premium White Kandora", "كندورة بيضاء فاخرة"},
				Body: T{"<p>Crisp Japanese cotton with a hand-stitched collar and a classic tarboosh.</p>", "<p>قطن ياباني ناعم بياقة مخيطة يدوياً وطربوش كلاسيكي.</p>"},
				Type: kandora, Vendor: "Al Bait", Price: 459, Options: []Option{colours(cWhite), sizes("54", "56", "58", "60")}, Tags: []string{"men", "cotton"}, Grams: 650},
			{Key: "emirati-kandora", Art: "kandora", Title: T{"Emirati Kandora", "كندورة إماراتية"},
				Body: T{"<p>A collarless Emirati cut with a long tassel, in breathable poly-cotton.</p>", "<p>قصة إماراتية بدون ياقة مع فراخة طويلة، من قطن مخلوط يسمح بالتهوية.</p>"},
				Type: kandora, Vendor: "Al Bait", Price: 379, Options: []Option{colours(cWhite, cCream), sizes("54", "56", "58", "60")}, Tags: []string{"men"}, Grams: 620, New: true},
			{Key: "kids-kandora", Art: "kandora", Title: T{"Kids Kandora", "كندورة أطفال"},
				Body: T{"<p>The same careful tailoring, sized for little ones from 4 to 12 years.</p>", "<p>نفس الخياطة المتقنة بمقاسات للصغار من ٤ إلى ١٢ سنة.</p>"},
				Type: kandora, Vendor: "Al Bait", Price: 159, Options: []Option{colours(cWhite), sizes("4Y", "6Y", "8Y", "10Y", "12Y")}, Tags: []string{"kids"}, Grams: 300},
			{Key: "chiffon-shayla", Art: "scarf", Title: T{"Chiffon Shayla", "شيلة شيفون"},
				Body: T{"<p>Soft chiffon that sits light and stays put, in colours that pair with every abaya.</p>", "<p>شيفون ناعم وخفيف يثبت في مكانه، بألوان تناسب كل عباية.</p>"},
				Type: scarves, Vendor: "Layali", Price: 69, Options: []Option{colours(cBlack, cBeige, cRose)}, Tags: []string{"chiffon"}, Grams: 120, Collections: []string{"accessories"}},
			{Key: "silk-hijab", Art: "scarf", Title: T{"Silk Hijab", "حجاب حرير"},
				Body: T{"<p>Pure mulberry silk with hand-rolled edges and a subtle sheen.</p>", "<p>حرير توت خالص بحواف ملفوفة يدوياً ولمعة هادئة.</p>"},
				Type: scarves, Vendor: "Sahra", Price: 189, Options: []Option{colours(cEmerald, cBurgundy, cSand)}, Tags: []string{"silk", "gift"}, Grams: 100, Collections: []string{"accessories"}, New: true},
			{Key: "ghutra", Art: "ghutra", Color: "#b3202f", Title: T{"Classic Ghutra", "غترة كلاسيكية"},
				Body: T{"<p>Fine cotton ghutra in the traditional red-and-white pattern.</p>", "<p>غترة قطنية ناعمة بالنقشة الحمراء والبيضاء التقليدية.</p>"},
				Type: acc, Vendor: "Al Bait", Price: 119, Tags: []string{"men"}, Grams: 150, Collections: []string{"accessories"}},
			{Key: "leather-sneakers", Art: "sneaker", Title: T{"Leather Sneakers", "حذاء رياضي جلد"},
				Body: T{"<p>Full-grain leather on a cushioned sole, made to be worn every day.</p>", "<p>جلد طبيعي كامل على نعل مريح، مصنوع للارتداء اليومي.</p>"},
				Type: shoes, Vendor: "Mashi", Price: 399, Options: []Option{colours(cWhite, cBlack), sizes("40", "41", "42", "43", "44", "45")}, Tags: []string{"unisex"}, Grams: 900, New: true},
			{Key: "runner-sneakers", Art: "sneaker", Title: T{"Runner Sneakers", "حذاء جري"},
				Body: T{"<p>A breathable knit upper and a light, springy foam sole.</p>", "<p>جزء علوي محبوك يسمح بالتهوية ونعل إسفنجي خفيف ومرن.</p>"},
				Type: shoes, Vendor: "Mashi", Price: 329, CompareAt: 389, Options: []Option{colours(cGrey, cNavy), sizes("40", "41", "42", "43", "44")}, Tags: []string{"sport"}, Grams: 700, Stock: stockMixed},
			{Key: "leather-sandals", Art: "sandal", Title: T{"Leather Na'al Sandals", "نعال جلد"},
				Body: T{"<p>Handmade leather sandals with a contoured footbed.</p>", "<p>نعال جلد مصنوعة يدوياً بقاعدة مريحة للقدم.</p>"},
				Type: shoes, Vendor: "Mashi", Price: 229, Options: []Option{colours(cBrown, cBlack), sizes("40", "41", "42", "43", "44", "45")}, Tags: []string{"men"}, Grams: 600},
			{Key: "womens-slides", Art: "sandal", Title: T{"Women's Slides", "صندل نسائي"},
				Body: T{"<p>Padded slides with a soft strap, for home and holiday.</p>", "<p>صندل مبطن بحزام ناعم، للبيت والإجازات.</p>"},
				Type: shoes, Vendor: "Mashi", Price: 149, Options: []Option{colours(cRose, cSand), sizes("36", "37", "38", "39", "40")}, Grams: 400, Stock: stockOut},
			{Key: "leather-tote", Art: "tote", Title: T{"Leather Tote Bag", "حقيبة توت جلد"},
				Body: T{"<p>Roomy enough for a laptop, with a zip pocket and gold-tone hardware.</p>", "<p>واسعة بما يكفي لحاسوب محمول، مع جيب بسحاب وإكسسوارات ذهبية.</p>"},
				Type: bags, Vendor: "Sahra", Price: 599, Options: []Option{colours(cCamel, cBlack)}, Tags: []string{"leather", "gift"}, Grams: 900, Collections: []string{"accessories"}, New: true},
			{Key: "crossbody-bag", Art: "crossbody", Title: T{"Crossbody Bag", "حقيبة كروس"},
				Body: T{"<p>A compact crossbody with an adjustable strap and three inner pockets.</p>", "<p>حقيبة كروس صغيرة بحزام قابل للتعديل وثلاثة جيوب داخلية.</p>"},
				Type: bags, Vendor: "Sahra", Price: 289, Options: []Option{colours(cEmerald, cBeige)}, Grams: 500, Collections: []string{"accessories"}},
			{Key: "evening-clutch", Art: "clutch", Title: T{"Evening Clutch", "حقيبة سهرة"},
				Body: T{"<p>Satin clutch with a magnetic clasp and a detachable chain.</p>", "<p>حقيبة سهرة من الساتان بإغلاق مغناطيسي وسلسلة قابلة للفصل.</p>"},
				Type: bags, Vendor: "Layali", Price: 199, Options: []Option{colours(cBurgundy, cGold)}, Tags: []string{"occasion"}, Grams: 300, Collections: []string{"accessories"}},
			{Key: "oud-perfume", Art: "perfume", Title: T{"Oud Al Layl Eau de Parfum", "عطر عود الليل"},
				Body: T{"<p>Smoky oud, saffron and rose: a rich evening scent that lingers. 100 ml.</p>", "<p>عود مدخن مع الزعفران والورد: عطر مسائي غني يدوم طويلاً. ١٠٠ مل.</p>"},
				Type: perfume, Vendor: "Dar Al Oud", Price: 450, Color: "#6d1f2c", Tags: []string{"oud", "bestseller"}, Grams: 450, Collections: []string{"accessories"}},
			{Key: "white-musk", Art: "perfume", Title: T{"White Musk Eau de Parfum", "عطر المسك الأبيض"},
				Body: T{"<p>Clean white musk with a soft floral heart. 50 ml.</p>", "<p>مسك أبيض نقي بقلب زهري ناعم. ٥٠ مل.</p>"},
				Type: perfume, Vendor: "Dar Al Oud", Price: 220, Color: "#e9e1d6", Grams: 300},
			{Key: "rose-attar", Art: "attar", Title: T{"Taif Rose Attar", "دهن ورد طائفي"},
				Body: T{"<p>Concentrated perfume oil of Taif rose. A few drops last all day. 12 ml.</p>", "<p>زيت عطري مركز من الورد الطائفي. قطرات قليلة تدوم طوال اليوم. ١٢ مل.</p>"},
				Type: perfume, Vendor: "Dar Al Oud", Price: 175, Color: "#b0405a", Tags: []string{"attar", "gift"}, Grams: 120, New: true},
			{Key: "classic-watch", Art: "watch", Title: T{"Classic Leather Watch", "ساعة جلد كلاسيكية"},
				Body: T{"<p>A slim steel case, sapphire glass and an Italian leather strap.</p>", "<p>علبة فولاذية رفيعة وزجاج سافير وحزام من الجلد الإيطالي.</p>"},
				Type: acc, Vendor: "Saa'a", Price: 690, Options: []Option{colours(cBrown, cBlack)}, Tags: []string{"gift"}, Grams: 250, Collections: []string{"accessories"}},
			{Key: "sunglasses", Art: "sunglasses", Title: T{"Desert Sunglasses", "نظارة شمسية"},
				Body: T{"<p>Polarised lenses with full UV protection, in a light acetate frame.</p>", "<p>عدسات مستقطبة بحماية كاملة من الأشعة فوق البنفسجية، بإطار أسيتات خفيف.</p>"},
				Type: acc, Vendor: "Saa'a", Price: 249, Options: []Option{colours(cCamel, cBlack)}, Grams: 150, Collections: []string{"accessories"}},
			{Key: "leather-wallet", Art: "wallet", Title: T{"Leather Card Wallet", "محفظة بطاقات جلد"},
				Body: T{"<p>Six card slots and a note pocket in vegetable-tanned leather.</p>", "<p>ست خانات للبطاقات وجيب للأوراق من جلد مدبوغ نباتياً.</p>"},
				Type: acc, Vendor: "Sahra", Price: 129, Options: []Option{colours(cNavy, cBrown)}, Tags: []string{"men", "gift"}, Grams: 120, Collections: []string{"accessories"}},
		},
		Articles: []Article{
			{Title: T{"How to choose your abaya size", "كيف تختارين مقاس عبايتك"}, Art: "abaya", Color: "#1c1a19", Tags: []string{"guides"},
				Summary: T{"<p>Length is everything. Here's how to measure.</p>", "<p>الطول هو الأهم. إليك طريقة القياس.</p>"},
				Body: T{"<p>Abaya sizes follow length, measured from the top of the shoulder to the floor. Stand straight in the shoes you'll wear most and measure along the back.</p><p>Between two sizes? Pick the longer one: a hem can always be taken up.</p>",
					"<p>تعتمد مقاسات العبايات على الطول، من أعلى الكتف حتى الأرض. قفي مستقيمة بالحذاء الذي ترتدينه غالباً وقيسي من الخلف.</p><p>بين مقاسين؟ اختاري الأطول، فيمكن دائماً تقصير الطرف.</p>"}},
			{Title: T{"Caring for silk and chiffon", "العناية بالحرير والشيفون"}, Art: "scarf", Color: "#1f5e4a", Tags: []string{"care"},
				Summary: T{"<p>Keep your scarves soft for years.</p>", "<p>حافظي على نعومة أوشحتك لسنوات.</p>"},
				Body: T{"<p>Hand wash in cool water with a mild detergent, roll in a towel to dry and iron on low heat with a cloth between.</p>",
					"<p>اغسليها يدوياً بماء بارد ومنظف لطيف، ولفيها بمنشفة لتجف، ثم اكويها على حرارة منخفضة مع قطعة قماش فاصلة.</p>"}},
			{Title: T{"Five looks for Eid", "خمس إطلالات للعيد"}, Art: "clutch", Color: "#6d1f2c", Tags: []string{"style"},
				Summary: T{"<p>From morning visits to evening gatherings.</p>", "<p>من زيارات الصباح إلى سهرات المساء.</p>"},
				Body: T{"<p>Pair an embroidered abaya with a satin clutch for the evening, or keep it light in linen for morning visits. Finish with a rose attar.</p>",
					"<p>نسقي عباية مطرزة مع حقيبة سهرة من الساتان للمساء، أو اختاري الكتان الخفيف لزيارات الصباح، واختمي بدهن الورد.</p>"}},
		},
		About:     aboutText("modest fashion and gifts", "الأزياء المحتشمة والهدايا"),
		FAQ:       faqText,
		SizeGuide: sizeGuide,
	}
}

var sizeGuide = T{
	`<p>Abayas are sized by length, from shoulder to floor.</p><table><thead><tr><th>Size</th><th>Length (inches)</th><th>Height (cm)</th></tr></thead><tbody><tr><td>52</td><td>52</td><td>150–155</td></tr><tr><td>54</td><td>54</td><td>155–160</td></tr><tr><td>56</td><td>56</td><td>160–167</td></tr><tr><td>58</td><td>58</td><td>167–175</td></tr></tbody></table><p>Shoes follow EU sizes.</p>`,
	`<p>تُقاس العبايات بالطول من الكتف حتى الأرض.</p><table><thead><tr><th>المقاس</th><th>الطول (إنش)</th><th>الطول (سم)</th></tr></thead><tbody><tr><td>52</td><td>52</td><td>150–155</td></tr><tr><td>54</td><td>54</td><td>155–160</td></tr><tr><td>56</td><td>56</td><td>160–167</td></tr><tr><td>58</td><td>58</td><td>167–175</td></tr></tbody></table><p>مقاسات الأحذية بالمقاس الأوروبي.</p>`,
}

func aboutText(what, whatAr string) T {
	return T{
		"<p>We're a small team in the Gulf bringing you " + what + " we'd be proud to give to our own family. Every order is packed by hand and delivered fast.</p><p>This is sample content: replace it with your own story in Content → Pages.</p>",
		"<p>نحن فريق صغير في الخليج نقدم لكم " + whatAr + " نفخر بتقديمها لعائلاتنا. كل طلب يُغلّف يدوياً ويصل بسرعة.</p><p>هذا محتوى تجريبي: استبدله بقصتك من المحتوى ← الصفحات.</p>",
	}
}

var faqText = T{
	"<h3>How long does delivery take?</h3><p>Same or next day in the city, 2–4 days elsewhere.</p><h3>Can I pay cash on delivery?</h3><p>Yes, cash or card on delivery.</p><h3>What is your return policy?</h3><p>Unused items can be returned within 14 days.</p>",
	"<h3>كم يستغرق التوصيل؟</h3><p>في نفس اليوم أو اليوم التالي داخل المدينة، ومن ٢ إلى ٤ أيام لباقي المناطق.</p><h3>هل يمكنني الدفع عند الاستلام؟</h3><p>نعم، نقداً أو بالبطاقة عند الاستلام.</p><h3>ما هي سياسة الإرجاع؟</h3><p>يمكن إرجاع المنتجات غير المستخدمة خلال ١٤ يوماً.</p>",
}
