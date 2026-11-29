-- Parezraw (پارێزراو) initial schema and seeded guide flags

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE IF NOT EXISTS users (
    id             BIGSERIAL PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE,
    display_name   TEXT NOT NULL DEFAULT '',
    email          TEXT NOT NULL UNIQUE,
    bio            TEXT NOT NULL DEFAULT '',
    password_hash  TEXT NOT NULL,
    role           TEXT NOT NULL DEFAULT 'helper' CHECK (role IN ('helper', 'admin')),
    approved_count INT NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS sessions (
    id         TEXT PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions (expires_at);

CREATE TABLE IF NOT EXISTS works (
    id              BIGSERIAL PRIMARY KEY,
    slug            TEXT NOT NULL UNIQUE,
    media_type      TEXT NOT NULL CHECK (media_type IN ('anime', 'manga', 'movie', 'series', 'game', 'book')),
    external_source TEXT NOT NULL DEFAULT 'manual' CHECK (external_source IN ('anilist', 'tmdb', 'rawg', 'openlibrary', 'manual')),
    external_id     TEXT NOT NULL DEFAULT '',
    title_ckb       TEXT NOT NULL DEFAULT '',
    title_kmr       TEXT NOT NULL DEFAULT '',
    title_en        TEXT NOT NULL DEFAULT '',
    title_ar        TEXT NOT NULL DEFAULT '',
    title_ja        TEXT NOT NULL DEFAULT '',
    title_romaji    TEXT NOT NULL DEFAULT '',
    aliases         TEXT[] NOT NULL DEFAULT '{}',
    search_blob     TEXT NOT NULL DEFAULT '',
    synopsis_ckb    TEXT NOT NULL DEFAULT '',
    synopsis_en     TEXT NOT NULL DEFAULT '',
    synopsis_ar     TEXT NOT NULL DEFAULT '',
    genres          TEXT[] NOT NULL DEFAULT '{}',
    release_year    INT,
    length_label    TEXT NOT NULL DEFAULT '',
    poster_path     TEXT NOT NULL DEFAULT '',
    flags           JSONB NOT NULL DEFAULT '{}'::jsonb,
    exceptions      JSONB NOT NULL DEFAULT '{}'::jsonb,
    max_level       SMALLINT NOT NULL DEFAULT 0 CHECK (max_level BETWEEN 0 AND 3),
    is_featured     BOOLEAN NOT NULL DEFAULT FALSE,
    featured_order  INT NOT NULL DEFAULT 0,
    kurdolphin_url  TEXT NOT NULL DEFAULT '',
    guide_version   INT NOT NULL DEFAULT 1,
    status          TEXT NOT NULL DEFAULT 'approved' CHECK (status IN ('approved', 'archived')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_works_search_blob_trgm ON works USING GIN (search_blob gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_works_visibility ON works (status, max_level, media_type);
CREATE UNIQUE INDEX IF NOT EXISTS idx_works_external_unique
    ON works (external_source, external_id)
    WHERE external_source <> 'manual';
CREATE INDEX IF NOT EXISTS idx_works_featured
    ON works (is_featured, featured_order)
    WHERE status = 'approved' AND is_featured = TRUE;

CREATE TABLE IF NOT EXISTS guide_flags (
    key          TEXT PRIMARY KEY,
    category     TEXT NOT NULL CHECK (category IN ('creedal', 'moral', 'games', 'exception')),
    sort_order   INT NOT NULL DEFAULT 0,
    labels       JSONB NOT NULL DEFAULT '{}'::jsonb,
    descriptions JSONB NOT NULL DEFAULT '{}'::jsonb,
    active       BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE IF NOT EXISTS work_helpers (
    work_id           BIGINT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    user_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    contribution_type TEXT NOT NULL CHECK (contribution_type IN ('initial', 'edit')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (work_id, user_id, contribution_type)
);

CREATE TABLE IF NOT EXISTS submissions (
    id                BIGSERIAL PRIMARY KEY,
    target_work_id    BIGINT REFERENCES works(id) ON DELETE SET NULL,
    submitter_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    submitter_ip_hash TEXT NOT NULL DEFAULT '',
    payload           JSONB NOT NULL,
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    admin_note        TEXT NOT NULL DEFAULT '',
    reviewed_by       BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_submissions_status_created ON submissions (status, created_at);

CREATE TABLE IF NOT EXISTS reports (
    id               BIGSERIAL PRIMARY KEY,
    work_id          BIGINT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    reporter_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reporter_ip_hash TEXT NOT NULL DEFAULT '',
    reason           TEXT NOT NULL,
    suggested_flags  JSONB,
    status           TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'resolved', 'dismissed')),
    reviewed_by      BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at      TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_reports_status_created ON reports (status, created_at);

CREATE TABLE IF NOT EXISTS app_settings (
    key             TEXT PRIMARY KEY,
    value_encrypted BYTEA,
    is_secret       BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS api_cache (
    cache_key  TEXT PRIMARY KEY,
    payload    JSONB NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_api_cache_expires ON api_cache (expires_at);

-- Seed the 11 content flags + 3 positive exceptions in all 6 locales
INSERT INTO guide_flags (key, category, sort_order, labels, descriptions, active) VALUES
(
    'blasphemy',
    'creedal',
    10,
    '{
        "ckb": "کوفری و بێڕێزیی عەقیدەیی",
        "kmr": "Kufr û Bêrêziya Eqîdeyî",
        "ar": "الكفر والمساس بالعقيدة",
        "fa": "کفر و توهین به مقدسات",
        "en": "Blasphemy & Creedal Issues",
        "tr": "Küfür ve İnanç İhlali"
    }'::jsonb,
    '{
        "ckb": "گاڵتەکردن بە خودا یان پێغەمبەران و ئایین، بانگەشە بۆ عەقیدەی نائیسلامی، یان پەرستنی غەیری خودا لە یاریدا.",
        "kmr": "Tinazî bi Xwedê, pêxemberan an olê, belavkirina baweriyên ne-Îslamî, an perestina ji bilî Xwedê di lîstikan de.",
        "ar": "الاستهزاء بالله أو الأنبياء أو الدين، أو الترويج لعقائد غير إسلامية، أو عبادة غير الله داخل الألعاب.",
        "fa": "توهین یا تمسخر خدا، پیامبران و دین، ترویج عقاید غیراسلامی، یا پرستش غیر خدا در بازی‌ها.",
        "en": "Mocking God, prophets, or religion; promoting non-Islamic creeds; or in-game worship of other than Allah.",
        "tr": "Allah''a, peygamberlere veya dine hakaret, İslam dışı inançların propagandası ya da oyunda Allah''tan başkasına ibadet."
    }'::jsonb,
    TRUE
),
(
    'magic',
    'creedal',
    20,
    '{
        "ckb": "جادوو و سیحر",
        "kmr": "Sêhr û Cadu",
        "ar": "السحر والشعوذة",
        "fa": "جادو و سحر",
        "en": "Magic & Occult",
        "tr": "Büyü ve Sihir"
    }'::jsonb,
    '{
        "ckb": "نیشاندانی جادوو، هێمای سیحری، فاڵگرتنەوە، یان پشتبەستن بە هێزی نهێنی و غەیبزانی.",
        "kmr": "Nîşandana sêhrê, sembolên cadûyî, falgerî an xebitandina hêzên veşartî û xeybzaniyê.",
        "ar": "تصوير السحر أو الرموز الطلسمية أو الكهانة والعرافة أو استحضار القوى الخفية.",
        "fa": "نمایش جادو، نمادهای جادوگری، فالگیری و پیشگویی یا استفاده از نیروهای ماورایی باطل.",
        "en": "Magic, occult symbols, sorcery, divination, or fortune-telling.",
        "tr": "Büyü, okült semboller, sihirbazlık, falcılık ve kehanet unsurları."
    }'::jsonb,
    TRUE
),
(
    'sex',
    'moral',
    30,
    '{
        "ckb": "دیمەنی سێکسی",
        "kmr": "Dîmenên Zayendî",
        "ar": "المشاهد الجنسية",
        "fa": "صحنه‌های جنسی",
        "en": "Sexual Content",
        "tr": "Cinsel İçerik"
    }'::jsonb,
    '{
        "ckb": "دیمەنی سێکسی ئاشکرا یان بە ڕوونی ئاماژەپێکراو لە فیلم، زنجیرە، یان چیرۆکدا.",
        "kmr": "Dîmenên zayendî yên eşkere an jî bi awayekî zelal têne nîşandan.",
        "ar": "المشاهد الجنسية الصريحة أو الموحى بها بشكل واضح.",
        "fa": "صحنه‌های جنسی آشکار یا دارای اشاره صریح و واضح.",
        "en": "Explicit or clearly implied sexual scenes.",
        "tr": "Açık veya belirgin biçimde ima edilen cinsel sahneler."
    }'::jsonb,
    TRUE
),
(
    'nudity',
    'moral',
    40,
    '{
        "ckb": "ڕووتی و نیمچەڕووتی",
        "kmr": "Tazîbûn û Cilên Vekirî",
        "ar": "العري والملابس الفاضحة",
        "fa": "برهنگی و پوشش نامناسب",
        "en": "Nudity & Revealing Attire",
        "tr": "Çıplaklık ve Açık Giyim"
    }'::jsonb,
    '{
        "ckb": "جلوبەرگی ڕووت و نیمچەڕووت (جلی مەلەوانی، جلی ژێرەوە، دەرکەوتنی عەورەت) یان ڕووتبوونەوەی تەواو و بەشەکی.",
        "kmr": "Cilên vekirî (cilên avjeniyê, kincên binî, eşkerekirina ewrêtê) an tazîbûna temam û beşî.",
        "ar": "الملابس الفاضحة (ملابس السباحة أو الداخلية أو كشف العورة) أو العري الجزئي أو الكامل.",
        "fa": "پوشش نامناسب (لباس شنا، لباس زیر، نمایان شدن عورت) یا برهنگی جزئی و کامل.",
        "en": "Revealing clothing (swimwear, underwear, exposed awrah) or partial/full nudity.",
        "tr": "Açık saçık kıyafetler (mayo, iç çamaşırı, avret yerlerinin görünmesi) veya kısmi/tam çıplaklık."
    }'::jsonb,
    TRUE
),
(
    'lgbt',
    'moral',
    50,
    '{
        "ckb": "هاوڕەگەزبازی و ڕەگەزگۆڕین",
        "kmr": "Hevzayendîtî û Guherîna Zayendê",
        "ar": "الشذوذ والتحول الجنسي",
        "fa": "همجنس‌گرایی و تغییر جنسیت",
        "en": "LGBT Themes",
        "tr": "LGBT Temaları"
    }'::jsonb,
    '{
        "ckb": "نیشاندان یان بانگەشەکردن بۆ هاوڕەگەزبازی یان گۆڕینی ڕەگەز.",
        "kmr": "Nîşandan an propagandaya hevzayendîtî û guherîna zayendê.",
        "ar": "تصوير أو الترويج للمثلية الجنسية أو التحول الجنسي.",
        "fa": "نمایش یا ترویج همجنس‌گرایی و تغییر جنسیت.",
        "en": "Depiction or promotion of homosexuality or transgender themes.",
        "tr": "Eşcinsellik veya cinsiyet değiştirme temalarının gösterimi ya da propagandası."
    }'::jsonb,
    TRUE
),
(
    'shocking',
    'moral',
    60,
    '{
        "ckb": "توندوتیژیی سەخت و شۆکێنەر",
        "kmr": "Şîdeta Giran û Şokker",
        "ar": "العنف المفرط والمشاهد الصادمة",
        "fa": "خشونت شدید و صحنه‌های تکان‌دهنده",
        "en": "Shocking & Graphic Content",
        "tr": "Şiddet ve Şok Edici İçerik"
    }'::jsonb,
    '{
        "ckb": "خوێنڕشتنی قێزەون، ئەشکەنجەدان، خۆکوشتن، دەستدرێژیی سێکسی، یان دڕندەییی زۆر لە یاریدا.",
        "kmr": "Xwînrijandina giran, îşkence, xwekuştin, destdirêjiya zayendî an hovîtiya zêde.",
        "ar": "الدموية المفرطة، التعذيب، الانتحار، الاغتصاب، أو القسوة البالغة التي يمارسها اللاعب.",
        "fa": "خونریزی شدید، شکنجه، خودکشی، تجاوز یا خشونت و قساوت افراطی در بازی.",
        "en": "Graphic gore, torture, suicide, sexual assault, or player-inflicted cruelty.",
        "tr": "Aşırı kan ve vahşet, işkence, intihar, cinsel saldırı veya oyuncunun uyguladığı zulüm."
    }'::jsonb,
    TRUE
),
(
    'substances',
    'moral',
    70,
    '{
        "ckb": "مەی و ماددە هۆشبەرەکان و قومار",
        "kmr": "Alkol, Madeyên Hişbir û Qumar",
        "ar": "المسكرات والمخدرات والقمار",
        "fa": "الکل، مواد مخدر و قمار",
        "en": "Alcohol, Drugs & Gambling",
        "tr": "Alkol, Uyuşturucu ve Kumar"
    }'::jsonb,
    '{
        "ckb": "نیشاندان یان هاندانی خواردنەوەی مەی، بەکارهێنانی ماددەی هۆشبەر، یان قومارکردن (جگە لە جگەرەکێشان).",
        "kmr": "Nîşandan an teşwîqkirina vexwarina alkolê, bikaranîna madeyên hişbir an qumarê (ji bilî cixarê).",
        "ar": "تصوير أو ترويج الخمور والمخدرات أو القمار (باستثناء التدخين).",
        "fa": "نمایش یا ترویج مشروبات الکلی، مواد مخدر و قمار (به جز سیگار کشیدن).",
        "en": "Depiction or promotion of alcohol, drugs, or gambling (excludes smoking).",
        "tr": "Alkol, uyuşturucu veya kumarın gösterimi ya da özendirilmesi (sigara hariç)."
    }'::jsonb,
    TRUE
),
(
    'temptation',
    'moral',
    80,
    '{
        "ckb": "ماچ و دیمەنی ورووژێنەر",
        "kmr": "Maçkirin û Dîmenên Hişyarîker",
        "ar": "القبلات والإغراء",
        "fa": "بوسه و صحنه‌های وسوسه‌انگیز",
        "en": "Temptation & Suggestive Scenes",
        "tr": "Öpüşme ve Müstehcen İmalar"
    }'::jsonb,
    '{
        "ckb": "ماچکردن، گفتوگۆ یان جووڵەی ورووژێنەر، و وێنەگرتنی سەرنجڕاکێش و هاندەری هەوەس.",
        "kmr": "Maçkirin, axaftin an tevgerên şehwetdar û dîmenên xapînok.",
        "ar": "القبلات، الحوارات أو الإيماءات المثيرة، والتصوير الإغرائي.",
        "fa": "بوسیدن، گفتگوها یا حرکات وسوسه‌انگیز و تصویربرداری تحریک‌آمیز.",
        "en": "Kissing, suggestive dialogue or gestures, and seductive framing.",
        "tr": "Öpüşme, müstehcen diyalog veya jestler ve baştan çıkarıcı sahneleme."
    }'::jsonb,
    TRUE
),
(
    'addiction',
    'games',
    90,
    '{
        "ckb": "میکانیزمی ئالوودەبوون (FOMO)",
        "kmr": "Mekanîzmayên Tiryakbûnê",
        "ar": "آليات الإدمان اليومي",
        "fa": "مکانیزم‌های اعتیادآور بازی",
        "en": "Addiction & FOMO Mechanics",
        "tr": "Bağımlılık ve FOMO Mekanikleri"
    }'::jsonb,
    '{
        "ckb": "چوونەژوورەوەی ڕۆژانەی ناچاری، زنجیرەی پاداشت (Streak)، یان ترساندن لە لەدەستدانی دەرفەت.",
        "kmr": "Têketina rojane ya mecbûrî, zincîra xelatan an mekanîzmayên FOMO.",
        "ar": "إلزامية تسجيل الدخول اليومي أو سلاسل المكافآت المصممة لإثارة الخوف من الفوات.",
        "fa": "الزام ورود روزانه، پاداش‌های زنجیره‌ای و ترس از دست دادن فرصت (FOMO).",
        "en": "Daily login obligations, streak pressures, or fear-of-missing-out (FOMO) mechanics.",
        "tr": "Günlük giriş zorunluluğu, seri ödülleri veya fırsat kaçırma korkusu (FOMO) mekanikleri."
    }'::jsonb,
    TRUE
),
(
    'pay_to_win',
    'games',
    100,
    '{
        "ckb": "پارەدان بۆ بردنەوە",
        "kmr": "Pere Bide da ku Biserkevî",
        "ar": "الدفع مقابل الفوز",
        "fa": "پرداخت برای پیروزی",
        "en": "Pay-to-Win",
        "tr": "Kazanmak İçin Öde (P2W)"
    }'::jsonb,
    '{
        "ckb": "بەستنەوەی پێشکەوتن یان سەرکەوتنی یاری بە خەرجکردنی پارەی ڕاستەقینە.",
        "kmr": "Girêdana pêşketin an serketina di lîstikê de bi xerckirina pereyê rastîn.",
        "ar": "ربط التقدم في اللعب أو التفوق على الآخرين بإنفاق أموال حقيقية.",
        "fa": "وابسته کردن پیشرفت یا برتری در بازی به پرداخت پول واقعی.",
        "en": "Real-money spending tied directly to gameplay progression or competitive advantage.",
        "tr": "Oyun içi ilerlemenin veya üstünlüğün gerçek para harcamaya bağlı olması."
    }'::jsonb,
    TRUE
),
(
    'gambling_mtx',
    'games',
    110,
    '{
        "ckb": "گاچا و سندووقی بەخت (Loot Box)",
        "kmr": "Sandiqên Bext û Gaça",
        "ar": "صناديق الحظ والغاتشا",
        "fa": "جعبه‌های شانس و گاچا",
        "en": "Loot Boxes & Gacha",
        "tr": "Şans Kutuları ve Gacha"
    }'::jsonb,
    '{
        "ckb": "سندووقی نهێنی یان ڕاکێشانی هەڕەمەکی بە پارەی ڕاستەقینە کە شێوەی قوماری هەیە.",
        "kmr": "Sandiqên bextê an kişandina tesadufî bi pereyê rastîn.",
        "ar": "صناديق الغنائم أو السحوبات العشوائية المدفوعة بأموال حقيقية.",
        "fa": "لوت‌باکس‌ها و قرعه‌کشی‌های تصادفی پولی مشابه قمار.",
        "en": "Loot boxes or gacha random paid draws resembling gambling.",
        "tr": "Kumar benzeri ücretli rastgele çekilişler, gacha veya şans kutuları."
    }'::jsonb,
    TRUE
),
(
    'no_music',
    'exception',
    120,
    '{
        "ckb": "بێ مۆسیقا و گۆرانی",
        "kmr": "Bê Muzîk û Stran",
        "ar": "خالي من الموسيقى",
        "fa": "بدون موسیقی",
        "en": "No Music",
        "tr": "Müziksiz"
    }'::jsonb,
    '{
        "ckb": "بەرهەمەکە بەتەواوی بێ مۆسیقا و گۆرانییە (یان دەتوانرێت مۆسیقا لە ڕێکخستنەکاندا بکوژێنرێتەوە).",
        "kmr": "Berhem bi tevahî bê muzîk û stran e (an muzîk dikare di mîhengan de were girtin).",
        "ar": "العمل خالٍ تماماً من الموسيقى والأغاني (أو يمكن كتمها كلياً من الإعدادات).",
        "fa": "اثر کاملاً بدون موسیقی و آواز است (یا می‌توان موسیقی را در تنظیمات قطع کرد).",
        "en": "Completely free of music and songs.",
        "tr": "Tamamen müzik ve şarkı içermez."
    }'::jsonb,
    TRUE
),
(
    'no_profanity',
    'exception',
    130,
    '{
        "ckb": "بێ جوێن و قسەی ناشیرین",
        "kmr": "Bê Çêr û Gotinên Kirêt",
        "ar": "خالي من الألفاظ البذيئة",
        "fa": "بدون الفاظ رکیک",
        "en": "No Profanity",
        "tr": "Küfürsüz"
    }'::jsonb,
    '{
        "ckb": "بەرهەمەکە بێ جوێندان و قسەی ناشیرین و سووکایەتیی زمانەوانییە.",
        "kmr": "Berhem bê çêr, xeberên kirêt û gotinên bêrêz e.",
        "ar": "العمل خالٍ من الشتائم والألفاظ البذيئة والنابية.",
        "fa": "اثر عاری از فحش، ناسزا و کلمات رکیک است.",
        "en": "Free of profanity, slurs, and bad language.",
        "tr": "Küfür, argo ve kötü söz içermez."
    }'::jsonb,
    TRUE
),
(
    'no_romance',
    'exception',
    140,
    '{
        "ckb": "بێ پەیوەندیی سۆزداریی ناشەرعی",
        "kmr": "Bê Têkiliyên Evîndarî yên Ne-şerî",
        "ar": "خالي من العلاقات العاطفية المحرمة",
        "fa": "بدون روابط عاشقانه نامشروع",
        "en": "No Non-Marital Romance",
        "tr": "Evlilik Dışı Romantizm Yok"
    }'::jsonb,
    '{
        "ckb": "بەرهەمەکە بێ پەیوەندیی سۆزداری و دڵداریی دەرەوەی چوارچێوەی هاوسەرگیرییە.",
        "kmr": "Berhem bê têkiliyên evîndarî yên derveyî zewacê ye.",
        "ar": "العمل خالٍ من العلاقات العاطفية والغرامية خارج إطار الزواج.",
        "fa": "اثر فاقد روابط عاشقانه و عاطفی خارج از چارچوب ازدواج است.",
        "en": "Free of non-marital romantic relationships.",
        "tr": "Evlilik dışı romantik ilişkiler içermez."
    }'::jsonb,
    TRUE
)
ON CONFLICT (key) DO NOTHING;
