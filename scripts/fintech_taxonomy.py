"""Industry Radar reference data shared by the n8n generator and the Python fetcher.

Edit geography, brands, signals, sources and press lists here; then regenerate the n8n workflows with
scripts/n8n-fintech-workflows.py. scripts/fintech_radar.py reads this module directly.
"""
from __future__ import annotations


def country(name, cb=None, langs=('en',), fr=None, ar=None, aliases=(), flags=(), tavily=True):
    """tavily: True uses the lowercased name, a string overrides it, None disables Tavily's country filter."""
    return {
        'name': name, 'fr': fr, 'ar': ar, 'langs': list(langs), 'cb': [cb] if isinstance(cb, str) else list(cb or []),
        'aliases': list(aliases), 'flags': list(flags),
        'tavily': name.lower() if tavily is True else tavily,
    }


EMBARGO = ('embargo',)
FR, AR, FRAR, PT, ES = ('en', 'fr'), ('en', 'ar'), ('en', 'fr', 'ar'), ('en', 'pt'), ('en', 'es')
BCEAO, BEAC = 'bceao.int', 'beac.int'

TAXONOMY = [
    {'name': 'Africa', 'fr': 'Afrique', 'ar': 'أفريقيا', 'sales_region': 'Africa', 'aliases': [], 'regions': [
        {'name': 'North Africa', 'fr': "Afrique du Nord", 'ar': 'شمال أفريقيا', 'aliases': ['Maghreb'], 'countries': [
            country('Algeria', 'bank-of-algeria.dz', FRAR, 'Algérie', 'الجزائر'),
            country('Egypt', 'cbe.org.eg', AR, 'Égypte', 'مصر'),
            country('Libya', 'cbl.gov.ly', AR, 'Libye', 'ليبيا'),
            country('Morocco', 'bkam.ma', FRAR, 'Maroc', 'المغرب'),
            country('Tunisia', 'bct.gov.tn', FRAR, 'Tunisie', 'تونس'),
            country('Sudan', 'cbos.gov.sd', AR, 'Soudan', 'السودان'),
            country('Mauritania', 'bcm.mr', FRAR, 'Mauritanie', 'موريتانيا'),
        ]},
        {'name': 'West Africa', 'fr': "Afrique de l'Ouest", 'ar': 'غرب أفريقيا', 'aliases': ['UEMOA', 'WAEMU', 'ECOWAS'], 'countries': [
            country('Nigeria', 'cbn.gov.ng', fr='Nigéria', ar='نيجيريا'),
            country('Ghana', 'bog.gov.gh', ar='غانا'),
            country('Senegal', BCEAO, FR, 'Sénégal', 'السنغال'),
            country("Côte d'Ivoire", BCEAO, FR, "Côte d'Ivoire", 'ساحل العاج', ['Ivory Coast', "Cote d'Ivoire"], tavily=None),
            country('Benin', BCEAO, FR, 'Bénin'),
            country('Burkina Faso', BCEAO, FR),
            country('Mali', BCEAO, FR),
            country('Niger', BCEAO, FR, ar='النيجر'),
            country('Togo', BCEAO, FR),
            country('Guinea', 'bcrg-guinee.org', FR, 'Guinée', aliases=['Guinea Conakry']),
            country('Guinea-Bissau', BCEAO, PT, 'Guinée-Bissau', tavily=None),
            country('Sierra Leone', 'bsl.gov.sl', tavily=None),
            country('Liberia', 'cbl.org.lr'),
            country('The Gambia', 'cbg.gm', aliases=['Gambia'], tavily='gambia'),
            country('Cape Verde', 'bcv.cv', PT, 'Cap-Vert', aliases=['Cabo Verde']),
        ]},
        {'name': 'Central Africa', 'fr': 'Afrique centrale', 'ar': 'وسط أفريقيا', 'aliases': ['CEMAC'], 'countries': [
            country('Cameroon', BEAC, FR, 'Cameroun', 'الكاميرون'),
            country('DR Congo', 'bcc.cd', FR, 'République démocratique du Congo', 'الكونغو الديمقراطية',
                    ['DRC', 'RDC', 'Democratic Republic of the Congo', 'Congo-Kinshasa'], tavily=None),
            country('Republic of the Congo', BEAC, FR, 'Congo-Brazzaville', aliases=['Congo Brazzaville'], tavily='congo'),
            country('Gabon', BEAC, FR, ar='الغابون'),
            country('Chad', BEAC, FRAR, 'Tchad', 'تشاد'),
            country('Central African Republic', BEAC, FR, 'Centrafrique', aliases=['République centrafricaine']),
            country('Equatorial Guinea', BEAC, FR, 'Guinée équatoriale'),
        ]},
        {'name': 'East Africa', 'fr': "Afrique de l'Est", 'ar': 'شرق أفريقيا', 'aliases': ['Horn of Africa'], 'countries': [
            country('Kenya', 'centralbank.go.ke', ar='كينيا'),
            country('Ethiopia', 'nbe.gov.et', fr='Éthiopie', ar='إثيوبيا'),
            country('Tanzania', 'bot.go.tz', fr='Tanzanie', ar='تنزانيا'),
            country('Uganda', 'bou.or.ug', fr='Ouganda', ar='أوغندا'),
            country('Rwanda', 'bnr.rw', FR),
            country('Burundi', 'brb.bi', FR),
            country('Somalia', 'centralbank.gov.so', AR, 'Somalie', 'الصومال'),
            country('South Sudan', 'boss.gov.ss', fr='Soudan du Sud', ar='جنوب السودان'),
            country('Djibouti', 'banque-centrale.dj', FRAR, ar='جيبوتي'),
            country('Eritrea', fr='Érythrée', ar='إريتريا'),
        ]},
        {'name': 'Southern Africa', 'fr': 'Afrique australe', 'ar': 'الجنوب الأفريقي', 'aliases': ['SADC'], 'countries': [
            country('South Africa', 'resbank.co.za', fr='Afrique du Sud', ar='جنوب أفريقيا'),
            country('Zambia', 'boz.zm', fr='Zambie'),
            country('Zimbabwe', 'rbz.co.zw'),
            country('Mozambique', 'bancomoc.mz', PT),
            country('Angola', 'bna.ao', PT),
            country('Malawi', 'rbm.mw'),
            country('Botswana', 'bankofbotswana.bw'),
            country('Namibia', 'bon.com.na', fr='Namibie'),
            country('Madagascar', 'banky-foibe.mg', FR),
            country('Mauritius', 'bom.mu', FR, 'Maurice', aliases=['Ile Maurice']),
            country('Lesotho', 'centralbank.org.ls'),
            country('Eswatini', 'centralbank.org.sz', aliases=['Swaziland'], tavily=None),
        ]},
    ]},
    {'name': 'Middle East', 'fr': 'Moyen-Orient', 'ar': 'الشرق الأوسط', 'sales_region': 'Middle East', 'aliases': ['ME', 'MENA'], 'regions': [
        {'name': 'GCC', 'fr': 'pays du Golfe', 'ar': 'دول الخليج', 'aliases': ['Gulf', 'Gulf Cooperation Council'], 'countries': [
            country('Saudi Arabia', 'sama.gov.sa', AR, 'Arabie saoudite', 'السعودية', ['KSA']),
            country('United Arab Emirates', 'centralbank.ae', AR, 'Émirats arabes unis', 'الإمارات', ['UAE', 'Emirates']),
            country('Qatar', 'qcb.gov.qa', AR, ar='قطر'),
            country('Kuwait', 'cbk.gov.kw', AR, 'Koweït', 'الكويت'),
            country('Bahrain', 'cbb.gov.bh', AR, 'Bahreïn', 'البحرين'),
            country('Oman', 'cbo.gov.om', AR, ar='سلطنة عمان'),
        ]},
        {'name': 'Levant and Iraq', 'fr': 'Levant et Irak', 'ar': 'بلاد الشام والعراق', 'aliases': ['Levant'], 'countries': [
            country('Jordan', 'cbj.gov.jo', AR, 'Jordanie', 'الأردن'),
            country('Lebanon', 'bdl.gov.lb', FRAR, 'Liban', 'لبنان'),
            country('Iraq', 'cbi.iq', AR, 'Irak', 'العراق'),
            country('Palestine', 'pma.ps', AR, ar='فلسطين', tavily=None),
            country('Israel', 'boi.org.il', fr='Israël'),
            country('Syria', langs=AR, fr='Syrie', ar='سوريا', flags=EMBARGO),
        ]},
        {'name': 'Turkiye, Iran and Yemen', 'fr': 'Turquie, Iran et Yémen', 'ar': 'تركيا وإيران واليمن', 'aliases': [], 'countries': [
            country('Türkiye', 'tcmb.gov.tr', fr='Turquie', ar='تركيا', aliases=['Turkey'], tavily='turkey'),
            country('Yemen', langs=AR, fr='Yémen', ar='اليمن'),
            country('Iran', ar='إيران', flags=EMBARGO),
        ]},
    ]},
    {'name': 'Asia', 'fr': 'Asie', 'ar': 'آسيا', 'sales_region': 'India & Asia', 'aliases': ['India & Asia', 'APAC', 'Asia Pacific'], 'regions': [
        {'name': 'South Asia', 'fr': 'Asie du Sud', 'ar': 'جنوب آسيا', 'aliases': [], 'countries': [
            country('India', 'rbi.org.in', fr='Inde', ar='الهند'),
            country('Pakistan', 'sbp.org.pk', ar='باكستان'),
            country('Bangladesh', 'bb.org.bd'),
            country('Sri Lanka', 'cbsl.gov.lk'),
            country('Nepal', 'nrb.org.np', fr='Népal'),
            country('Bhutan', 'rma.org.bt', fr='Bhoutan'),
            country('Maldives', 'mma.gov.mv'),
            country('Afghanistan', 'dab.gov.af'),
        ]},
        {'name': 'Southeast Asia', 'fr': 'Asie du Sud-Est', 'ar': 'جنوب شرق آسيا', 'aliases': ['ASEAN', 'SEA'], 'countries': [
            country('Indonesia', 'bi.go.id', fr='Indonésie', ar='إندونيسيا'),
            country('Philippines', 'bsp.gov.ph'),
            country('Vietnam', 'sbv.gov.vn', aliases=['Viet Nam']),
            country('Thailand', 'bot.or.th', fr='Thaïlande'),
            country('Malaysia', 'bnm.gov.my', fr='Malaisie', ar='ماليزيا'),
            country('Singapore', 'mas.gov.sg', fr='Singapour'),
            country('Myanmar', 'cbm.gov.mm', aliases=['Burma']),
            country('Cambodia', 'nbc.gov.kh', fr='Cambodge'),
            country('Laos', 'bol.gov.la', tavily=None),
        ]},
        {'name': 'East Asia', 'fr': "Asie de l'Est", 'ar': 'شرق آسيا', 'aliases': [], 'countries': [
            country('China', 'pbc.gov.cn', fr='Chine', ar='الصين'),
            country('Japan', 'boj.or.jp', fr='Japon'),
            country('South Korea', 'bok.or.kr', fr='Corée du Sud', aliases=['Korea']),
            country('Taiwan', 'cbc.gov.tw'),
            country('Hong Kong', 'hkma.gov.hk', tavily=None),
            country('Mongolia', 'mongolbank.mn', fr='Mongolie'),
            country('North Korea', fr='Corée du Nord', aliases=['DPRK'], flags=EMBARGO),
        ]},
        {'name': 'Central Asia', 'fr': 'Asie centrale', 'ar': 'آسيا الوسطى', 'aliases': [], 'countries': [
            country('Kazakhstan', 'nationalbank.kz'),
            country('Uzbekistan', 'cbu.uz', fr='Ouzbékistan'),
            country('Kyrgyzstan', 'nbkr.kg', fr='Kirghizistan', aliases=['Kyrgyz Republic'], flags=('no_hw_delivery',)),
            country('Tajikistan', 'nbt.tj', fr='Tadjikistan'),
            country('Turkmenistan', fr='Turkménistan'),
        ]},
        {'name': 'Oceania', 'fr': 'Océanie', 'ar': 'أوقيانوسيا', 'aliases': ['Pacific'], 'countries': [
            country('Australia', 'rba.gov.au', fr='Australie'),
            country('New Zealand', 'rbnz.govt.nz', fr='Nouvelle-Zélande'),
            country('Papua New Guinea', 'bankpng.gov.pg'),
            country('Fiji', 'rbf.gov.fj', fr='Fidji'),
        ]},
    ]},
    {'name': 'Europe', 'fr': 'Europe', 'ar': 'أوروبا', 'sales_region': 'Europe', 'aliases': ['EU'], 'regions': [
        {'name': 'Western Europe', 'fr': "Europe de l'Ouest", 'ar': 'أوروبا الغربية', 'aliases': [], 'countries': [
            country('United Kingdom', 'bankofengland.co.uk', fr='Royaume-Uni', aliases=['UK', 'Britain', 'Great Britain']),
            country('Ireland', 'centralbank.ie', fr='Irlande'),
            country('France', 'banque-france.fr', FR, ar='فرنسا'),
            country('Germany', 'bundesbank.de', fr='Allemagne', ar='ألمانيا'),
            country('Netherlands', 'dnb.nl', fr='Pays-Bas'),
            country('Belgium', 'nbb.be', FR, 'Belgique'),
            country('Luxembourg', 'bcl.lu', FR),
            country('Switzerland', 'snb.ch', FR, 'Suisse'),
            country('Austria', 'oenb.at', fr='Autriche'),
        ]},
        {'name': 'Northern Europe', 'fr': 'Europe du Nord', 'ar': 'شمال أوروبا', 'aliases': ['Nordics', 'Baltics'], 'countries': [
            country('Sweden', 'riksbank.se', fr='Suède'),
            country('Norway', 'norges-bank.no', fr='Norvège'),
            country('Denmark', 'nationalbanken.dk', fr='Danemark'),
            country('Finland', 'suomenpankki.fi', fr='Finlande'),
            country('Iceland', 'sedlabanki.is', fr='Islande'),
            country('Estonia', 'eestipank.ee', fr='Estonie'),
            country('Latvia', 'bank.lv', fr='Lettonie'),
            country('Lithuania', 'lb.lt', fr='Lituanie'),
        ]},
        {'name': 'Southern Europe', 'fr': 'Europe du Sud', 'ar': 'جنوب أوروبا', 'aliases': [], 'countries': [
            country('Spain', 'bde.es', ES, 'Espagne', 'إسبانيا'),
            country('Portugal', 'bportugal.pt', PT),
            country('Italy', 'bancaditalia.it', fr='Italie'),
            country('Greece', 'bankofgreece.gr', fr='Grèce'),
            country('Malta', 'centralbankmalta.org', fr='Malte'),
            country('Cyprus', 'centralbank.cy', fr='Chypre'),
        ]},
        {'name': 'Eastern Europe', 'fr': "Europe de l'Est", 'ar': 'أوروبا الشرقية', 'aliases': ['CEE', 'Caucasus'], 'countries': [
            country('Poland', 'nbp.pl', fr='Pologne'),
            country('Czech Republic', 'cnb.cz', fr='République tchèque', aliases=['Czechia']),
            country('Slovakia', 'nbs.sk', fr='Slovaquie'),
            country('Hungary', 'mnb.hu', fr='Hongrie'),
            country('Romania', 'bnr.ro', fr='Roumanie'),
            country('Bulgaria', 'bnb.bg', fr='Bulgarie'),
            country('Croatia', 'hnb.hr', fr='Croatie'),
            country('Slovenia', 'bsi.si', fr='Slovénie'),
            country('Serbia', 'nbs.rs', fr='Serbie'),
            country('Ukraine', 'bank.gov.ua', ar='أوكرانيا'),
            country('Moldova', 'bnm.md', fr='Moldavie'),
            country('Georgia', 'nbg.gov.ge', fr='Géorgie'),
            country('Armenia', 'cba.am', fr='Arménie'),
            country('Azerbaijan', 'cbar.az', fr='Azerbaïdjan'),
            country('Russia', fr='Russie', ar='روسيا', flags=EMBARGO),
            country('Belarus', fr='Biélorussie', flags=EMBARGO),
        ]},
    ]},
    {'name': 'Americas', 'fr': 'Amériques', 'ar': 'الأمريكتان', 'sales_region': 'Americas', 'aliases': ['America', 'LatAm', 'Latin America'], 'regions': [
        {'name': 'North America', 'fr': 'Amérique du Nord', 'ar': 'أمريكا الشمالية', 'aliases': [], 'countries': [
            country('United States', 'federalreserve.gov', fr='États-Unis', ar='الولايات المتحدة', aliases=['USA', 'US', 'U.S.']),
            country('Canada', 'bankofcanada.ca', FR),
            country('Mexico', 'banxico.org.mx', ES, 'Mexique', aliases=['México']),
        ]},
        {'name': 'Central America and Caribbean', 'fr': 'Amérique centrale et Caraïbes', 'ar': 'أمريكا الوسطى والكاريبي', 'aliases': ['Caribbean', 'Central America'], 'countries': [
            country('Guatemala', 'banguat.gob.gt', ES),
            country('Honduras', 'bch.hn', ES),
            country('El Salvador', 'bcr.gob.sv', ES, 'Salvador'),
            country('Costa Rica', 'bccr.fi.cr', ES),
            country('Panama', 'superbancos.gob.pa', ES, aliases=['Panamá']),
            country('Nicaragua', 'bcn.gob.ni', ES),
            country('Dominican Republic', 'bancentral.gov.do', ES, 'République dominicaine', aliases=['República Dominicana']),
            country('Jamaica', 'boj.org.jm', fr='Jamaïque'),
            country('Haiti', 'brh.ht', FR, 'Haïti'),
            country('Trinidad and Tobago', 'central-bank.org.tt', fr='Trinité-et-Tobago'),
            country('Cuba', langs=ES, flags=EMBARGO),
        ]},
        {'name': 'South America', 'fr': 'Amérique du Sud', 'ar': 'أمريكا الجنوبية', 'aliases': [], 'countries': [
            country('Brazil', 'bcb.gov.br', PT, 'Brésil', 'البرازيل', ['Brasil']),
            country('Argentina', 'bcra.gob.ar', ES, 'Argentine'),
            country('Colombia', 'banrep.gov.co', ES, 'Colombie'),
            country('Chile', 'bcentral.cl', ES, 'Chili'),
            country('Peru', 'bcrp.gob.pe', ES, 'Pérou', aliases=['Perú']),
            country('Ecuador', 'bce.fin.ec', ES, 'Équateur'),
            country('Bolivia', 'bcb.gob.bo', ES, 'Bolivie'),
            country('Paraguay', 'bcp.gov.py', ES),
            country('Uruguay', 'bcu.gub.uy', ES),
            country('Venezuela', 'bcv.org.ve', ES),
        ]},
    ]},
]

# Demonyms tag stories like "Kenyan regulator" or "opérateur sénégalais"; they are only used for detection.
DEMONYMS = {
    'Kenya': ['Kenyan'], 'Nigeria': ['Nigerian', 'nigérian', 'nigériane'], 'Ghana': ['Ghanaian', 'ghanéen', 'ghanéenne'],
    'Ethiopia': ['Ethiopian', 'éthiopien', 'éthiopienne'], 'Uganda': ['Ugandan'], 'Tanzania': ['Tanzanian'],
    'Rwanda': ['Rwandan', 'rwandais', 'rwandaise'], 'South Africa': ['South African', 'sud-africain', 'sud-africaine'],
    'Egypt': ['Egyptian', 'égyptien', 'égyptienne'], 'Morocco': ['Moroccan', 'marocain', 'marocaine'],
    'Algeria': ['Algerian', 'algérien', 'algérienne'], 'Tunisia': ['Tunisian', 'tunisien', 'tunisienne'],
    'Senegal': ['Senegalese', 'sénégalais', 'sénégalaise'], "Côte d'Ivoire": ['Ivorian', 'ivoirien', 'ivoirienne'],
    'Cameroon': ['Cameroonian', 'camerounais', 'camerounaise'], 'Zambia': ['Zambian'], 'Zimbabwe': ['Zimbabwean'],
    'Mozambique': ['Mozambican'], 'Angola': ['Angolan'], 'Malawi': ['Malawian'], 'Mali': ['Malian', 'malien', 'malienne'],
    'Burkina Faso': ['Burkinabe', 'burkinabè'], 'Somalia': ['Somali'], 'Sudan': ['Sudanese'],
    'Saudi Arabia': ['Saudi'], 'United Arab Emirates': ['Emirati'], 'Qatar': ['Qatari'], 'Kuwait': ['Kuwaiti'],
    'Bahrain': ['Bahraini'], 'Oman': ['Omani'], 'Jordan': ['Jordanian'], 'Lebanon': ['Lebanese', 'libanais', 'libanaise'],
    'Iraq': ['Iraqi'], 'Türkiye': ['Turkish'], 'Pakistan': ['Pakistani'], 'India': ['Indian'], 'Bangladesh': ['Bangladeshi'],
    'Sri Lanka': ['Sri Lankan'], 'Nepal': ['Nepali', 'Nepalese'], 'Indonesia': ['Indonesian'], 'Philippines': ['Filipino', 'Philippine'],
    'Vietnam': ['Vietnamese'], 'Malaysia': ['Malaysian'], 'Thailand': ['Thai'], 'Kazakhstan': ['Kazakh'], 'Uzbekistan': ['Uzbek'],
    'Kyrgyzstan': ['Kyrgyz'], 'Mexico': ['Mexican'], 'Brazil': ['Brazilian', 'brésilien'], 'Colombia': ['Colombian'],
    'Peru': ['Peruvian'], 'Chile': ['Chilean'], 'Argentina': ['Argentine', 'Argentinian'],
    'Iran': ['Iranian'], 'Russia': ['Russian'], 'Syria': ['Syrian'], 'Cuba': ['Cuban'], 'Belarus': ['Belarusian'], 'North Korea': ['North Korean'],
}
for _continent in TAXONOMY:
    for _region in _continent['regions']:
        for _country in _region['countries']:
            _country['detect'] = DEMONYMS.get(_country['name'], [])

# Brand dictionary: tags stories that name an operator or wallet but no country (for example "Airtel Money
# prices LSE listing"). Ambiguous short names (MoMo, Wave, Orange, Airtel alone, DANA) are deliberately omitted.
def brand(name, type_, country=None, continent=None, aliases=()):
    return {'name': name, 'type': type_, 'country': country, 'continent': continent, 'aliases': list(aliases)}


BRANDS = [
    brand('M-Pesa', 'mno_fintech', 'Kenya', aliases=['MPesa']), brand('Safaricom', 'telco', 'Kenya'),
    brand('Vodacom', 'telco', 'South Africa'), brand('MTN MoMo', 'mno_fintech', continent='Africa', aliases=['MoMo PSB', 'MTN Mobile Money']),
    brand('MTN', 'telco', continent='Africa', aliases=['MTN Group']), brand('Airtel Money', 'mno_fintech', continent='Africa'),
    brand('Airtel Africa', 'telco', continent='Africa'), brand('Telebirr', 'mno_fintech', 'Ethiopia'),
    brand('Ethio Telecom', 'telco', 'Ethiopia'), brand('Orange Money', 'mno_fintech', continent='Africa'),
    brand('Wave Mobile Money', 'fintech', 'Senegal'), brand('Moov Africa', 'telco', continent='Africa'),
    brand('Maroc Telecom', 'telco', 'Morocco'), brand('EcoCash', 'mno_fintech', 'Zimbabwe'),
    brand('OPay', 'fintech', 'Nigeria'), brand('PalmPay', 'fintech', 'Nigeria'), brand('Moniepoint', 'fintech', 'Nigeria'),
    brand('Flutterwave', 'fintech', 'Nigeria'), brand('Paystack', 'fintech', 'Nigeria'), brand('Chipper Cash', 'fintech', continent='Africa'),
    brand('Vodafone Cash', 'mno_fintech', 'Egypt'), brand('Fawry', 'fintech', 'Egypt'), brand('Djezzy', 'telco', 'Algeria'),
    brand('stc pay', 'mno_fintech', 'Saudi Arabia', aliases=['STC Bank']), brand('stc', 'telco', 'Saudi Arabia', aliases=['stc Group']),
    brand('Mobily', 'telco', 'Saudi Arabia'), brand('e& money', 'mno_fintech', 'United Arab Emirates', aliases=['Etisalat Wallet']),
    brand('Etisalat', 'telco', 'United Arab Emirates', aliases=['e& Group']), brand('Zain Cash', 'mno_fintech', 'Iraq', aliases=['ZainCash']),
    brand('Zain', 'telco', 'Kuwait'), brand('Ooredoo', 'telco', 'Qatar'), brand('Batelco', 'telco', 'Bahrain'), brand('Omantel', 'telco', 'Oman'),
    brand('Al Ansari Exchange', 'remittance', 'United Arab Emirates'), brand('Lulu Exchange', 'remittance', 'United Arab Emirates'),
    brand('JazzCash', 'mno_fintech', 'Pakistan'), brand('Easypaisa', 'mno_fintech', 'Pakistan'), brand('bKash', 'mno_fintech', 'Bangladesh'),
    brand('Nagad', 'fintech', 'Bangladesh'), brand('Paytm', 'fintech', 'India'), brand('PhonePe', 'fintech', 'India'),
    brand('Jio Financial', 'mno_fintech', 'India', aliases=['Jio Payments Bank']), brand('Airtel Payments Bank', 'mno_fintech', 'India'),
    brand('Bharti Airtel', 'telco', 'India'), brand('eSewa', 'fintech', 'Nepal'), brand('Khalti', 'fintech', 'Nepal'),
    brand('GCash', 'mno_fintech', 'Philippines'), brand('Telkomsel', 'telco', 'Indonesia'), brand('GoPay', 'fintech', 'Indonesia'),
    brand('TrueMoney', 'fintech', 'Thailand'), brand("Touch 'n Go", 'fintech', 'Malaysia'),
    brand('Mercado Pago', 'fintech', 'Argentina'), brand('Nubank', 'fintech', 'Brazil'), brand('Tigo Money', 'mno_fintech', continent='Americas'),
    brand('Huawei Mobile Money', 'competitor'), brand('Comviva', 'competitor', aliases=['mobiquity']),
]

# Stories only about occupied territory are dropped; other mentions are flagged for review.
OCCUPIED_UKRAINE = ['crimea', 'sevastopol', 'donetsk', 'luhansk', 'lugansk', 'occupied territories of ukraine', 'occupied ukraine']

# The 14 approved signals (Slide 15) plus partner co-sell, the sixth high-value buying signal (Slide 13).
# bucket names the Slide 13 high-value category a signal belongs to; None means standard priority.
SIGNALS = {
    'wallet_launch': {'name': 'Wallet launch or wallet interest', 'bucket': None, 'approved': True,
        'en': 'plans to launch digital wallet or mobile money service for the first time telecom bank',
        'fr': 'prévoit de lancer un portefeuille numérique service mobile money',
        'ar': 'تعتزم إطلاق محفظة رقمية خدمة الأموال عبر الهاتف المحمول'},
    'wallet_expansion': {'name': 'Wallet expansion intent', 'bucket': None, 'approved': True,
        'en': 'mobile money wallet expands into new countries cross-border corridors new segments',
        'fr': "mobile money s'étend à de nouveaux pays expansion du portefeuille",
        'ar': 'توسع المحفظة الرقمية إلى دول جديدة'},
    'digital_bank_license': {'name': 'Digital bank license', 'bucket': 'new_license', 'approved': True,
        'en': '"digital bank license" OR "EMI license" OR "PSP license" OR "payments bank" OR "remittance license" approved granted',
        'fr': 'agrément établissement de monnaie électronique licence de banque digitale accordée',
        'ar': 'منح ترخيص بنك رقمي ترخيص مزود خدمات الدفع'},
    'retail_super_app': {'name': 'Retail super-app interest', 'bucket': None, 'approved': True,
        'en': 'retail conglomerate super app consolidating loyalty payments commerce wallet',
        'fr': 'groupe de distribution super-application fidélité paiement commerce',
        'ar': 'تطبيق شامل لمجموعة تجزئة يجمع الولاء والمدفوعات'},
    'loyalty_wallet': {'name': 'Loyalty wallet interest', 'bucket': None, 'approved': True,
        'en': 'retailer or bank launches loyalty rewards programme integrated with payment wallet',
        'fr': 'programme de fidélité intégré au portefeuille de paiement',
        'ar': 'برنامج ولاء مدمج مع محفظة الدفع'},
    'instant_payment_rails': {'name': 'Instant payment country rails', 'bucket': 'mandate_national_rails', 'approved': True,
        'en': 'central bank launches "instant payment system" OR "real-time payments" OR "instant payment switch"',
        'fr': 'banque centrale lance un système de paiement instantané',
        'ar': 'البنك المركزي يطلق نظام المدفوعات الفورية'},
    'cbdc_preparation': {'name': 'CBDC preparation', 'bucket': 'mandate_national_rails', 'approved': True,
        'en': 'central bank CBDC pilot sandbox rollout retail digital currency',
        'fr': 'banque centrale pilote monnaie numérique de banque centrale',
        'ar': 'البنك المركزي تجربة العملة الرقمية'},
    'g2p_digitization': {'name': 'G2P digitization', 'bucket': 'mandate_national_rails', 'approved': True,
        'en': 'government social subsidies pensions relief payments paid via mobile wallets G2P',
        'fr': 'gouvernement paiement des aides sociales et pensions via mobile money',
        'ar': 'الحكومة صرف الدعم الاجتماعي والمعاشات عبر المحافظ الإلكترونية'},
    'cross_border_remittance': {'name': 'Cross-border remittance', 'bucket': 'remittance_corridor', 'approved': True,
        'en': '"cross-border remittance" corridor launch migrant workers diaspora GCC South Asia Africa',
        'fr': "lancement d'un corridor de transfert d'argent transfrontalier diaspora",
        'ar': 'إطلاق ممر للتحويلات المالية للعمالة الوافدة'},
    'platform_scalability_crisis': {'name': 'Platform scalability crisis', 'bucket': 'platform_pain', 'approved': True,
        'en': '"mobile money" OR "digital wallet" outage downtime fine "central bank directive" settlement failure',
        'fr': 'panne mobile money interruption de service amende banque centrale',
        'ar': 'عطل المحفظة الرقمية انقطاع الخدمة غرامة البنك المركزي'},
    'bnpl_interest': {'name': 'BNPL interest', 'bucket': None, 'approved': True,
        'en': 'bank or merchant launches buy now pay later BNPL embedded micro-lending at checkout',
        'fr': 'lancement paiement fractionné achetez maintenant payez plus tard microcrédit',
        'ar': 'إطلاق خدمة اشتر الآن وادفع لاحقا'},
    'mno_fintech_subsidiary': {'name': 'MNO fintech subsidiary', 'bucket': 'mno_carve_out', 'approved': True,
        'en': '"fintech spin-off" OR "carve-out" OR "fintech subsidiary" telecom operator mobile money',
        'fr': 'opérateur télécom filialisation activité mobile money filiale fintech',
        'ar': 'مشغل اتصالات فصل وحدة الأموال عبر الهاتف في شركة مستقلة'},
    'interoperability_mandate': {'name': 'Interoperability mandate', 'bucket': 'mandate_national_rails', 'approved': True,
        'en': 'central bank mandates wallet interoperability national QR code deadline',
        'fr': 'banque centrale impose interopérabilité des portefeuilles QR code national',
        'ar': 'البنك المركزي يلزم بالتشغيل البيني للمحافظ'},
    'embedded_lending_financial_inclusion': {'name': 'Retail embedded lending / Inclusion', 'bucket': None, 'approved': True,
        'en': 'retailer merchant working capital loans OR national financial inclusion strategy published',
        'fr': "prêts de fonds de roulement aux commerçants stratégie nationale d'inclusion financière",
        'ar': 'تمويل رأس المال العامل للتجار الاستراتيجية الوطنية للشمول المالي'},
    'partner_co_sell': {'name': 'Partner co-sell opening', 'bucket': 'partner_co_sell', 'approved': False,
        'en': 'Mastercard OR FIS OR Visa OR systems integrator signs payments modernization agreement bank telecom',
        'fr': 'accord de modernisation des paiements Mastercard intégrateur banque',
        'ar': 'اتفاقية تحديث أنظمة الدفع ماستركارد'},
}

# Slide 13/16 ranking hints. Priority markets rank higher; mature-market consumer stories and negative
# signals rank lower. Nothing here drops a result; classification and the ICP gate happen downstream.
PRIORITY_MARKETS = {'continents': ['Africa', 'Middle East'], 'regions': ['South Asia']}
MATURE_MARKETS = {'countries': ['United States'], 'regions': ['Western Europe', 'Northern Europe', 'Southern Europe']}
NEGATIVE_PATTERNS = {
    'crypto_trading': r'meme ?coin|\bnfts?\b|altcoin|crypto|bitcoin|stablecoin|crypto-?assets?|\bvasp\b|\bmica\b|\bdlt\b|token price|web3|blockchain trading|العملات المشفرة|كريبتو|cryptomonnaie',
    'card_issuing_only': r'(launch|issu)\w* (a |new )?(prepaid |debit |credit |virtual )?cards?\b|card[- ]issuing',
    'competitor_lock_in': r'huawei mobile money|comviva|mobiquity',
}
NEGATIVE_UNLESS = r'wallet|mobile money|ledger|lending|remittance|portefeuille|محفظة'
CRYPTO_DOMAINS = ['cryptonews.net', 'bitcoinmagazine.com', 'cryptoticker.io', 'cryptonomist.ch', 'coindesk.com', 'cointelegraph.com',
                  'decrypt.co', 'theblock.co', 'cryptoslate.com', 'bitcoin.com', 'beincrypto.com', 'u.today', 'ambcrypto.com', 'crypto.news']
BUYER_PATTERNS = {
    'telco': r'telecom|telco|mobile operator|mobile network|\bmno\b|operateur|اتصالات',
    'bank': r'\bbank|banque|\bbanco|بنك|مصرف',
    'government': r'central bank|ministry|government|regulator|gouvernement|ministere|banque centrale|حكومة|وزارة|البنك المركزي',
    'retailer': r'retailer|supermarket|retail group|e-commerce|distribution|تجزئة',
    'card_network_or_si': r'mastercard|\bvisa\b|\bfis\b|systems integrator|integrateur',
}

# Each pass is one Tavily query per language. Portal passes search official domains without a date
# filter, because regulator pages are usually undated; coverage passes are dated news searches.
PORTAL = {'kind': 'portal', 'topic': 'general', 'depth': 'advanced', 'dated': False}
COVERAGE = {'kind': 'coverage', 'topic': 'news', 'depth': 'basic', 'dated': True}
SOURCES = {
    'central_bank': {'name': 'Central bank portals', 'domains': 'central_bank',
        'passes': [{**PORTAL, 'domains': True}, COVERAGE],
        'short': {'en': 'central bank', 'fr': 'banque centrale', 'ar': 'البنك المركزي'},
        'en': 'central bank circular directive licence regulation payments',
        'fr': 'banque centrale circulaire instruction agrément paiement',
        'ar': 'البنك المركزي تعميم ترخيص تعليمات المدفوعات'},
    'regulatory_gazette': {'name': 'Regulatory gazettes',
        'passes': [PORTAL, COVERAGE],
        'short': {'en': 'official gazette decree', 'fr': 'journal officiel décret', 'ar': 'الجريدة الرسمية قرار'},
        'en': 'official gazette decree payment services electronic money',
        'fr': 'journal officiel décret services de paiement monnaie électronique',
        'ar': 'الجريدة الرسمية قرار خدمات الدفع النقود الإلكترونية'},
    'trade_press': {'name': 'Trade press', 'domains': 'press',
        'passes': [{**COVERAGE, 'domains': True}],
        'short': {'en': '', 'fr': '', 'ar': ''},
        'en': 'fintech payments mobile money digital banking',
        'fr': 'fintech paiement mobile money banque digitale',
        'ar': 'التكنولوجيا المالية المدفوعات المحافظ الرقمية'},
    'earnings_call': {'name': 'Earnings calls and results',
        'passes': [COVERAGE],
        'short': {'en': 'earnings results', 'fr': 'résultats financiers', 'ar': 'النتائج المالية'},
        'en': 'earnings call quarterly results fintech mobile money revenue',
        'fr': "résultats trimestriels chiffre d'affaires mobile money",
        'ar': 'النتائج المالية الفصلية إيرادات الخدمات المالية'},
    'conference_agenda': {'name': 'Conference agendas',
        'passes': [{**PORTAL, 'depth': 'basic'}],
        'short': {'en': 'conference agenda', 'fr': 'conférence programme', 'ar': 'مؤتمر جدول الأعمال'},
        'en': 'fintech payments conference agenda speakers summit',
        'fr': 'conférence fintech programme intervenants sommet',
        'ar': 'مؤتمر التكنولوجيا المالية جدول الأعمال المتحدثون'},
    'people_move': {'name': 'People moves',
        'passes': [COVERAGE],
        'short': {'en': 'appointed', 'fr': 'nommé', 'ar': 'تعيين'},
        'en': 'appointed chief executive head of payments chief digital officer fintech bank telecom',
        'fr': 'nommé directeur général directeur des paiements',
        'ar': 'تعيين رئيس تنفيذي جديد'},
}
SIGNAL_PASS = [COVERAGE]

PRESS = {
    'global': ['finextra.com', 'fintechfutures.com', 'thepaypers.com', 'pymnts.com', 'mobileworldlive.com',
               'thefintechtimes.com', 'paymentscardsandmobile.com', 'ibsintelligence.com', 'restofworld.org',
               'techcrunch.com', 'gsma.com'],
    'Africa': ['techcabal.com', 'techpoint.africa', 'disrupt-africa.com', 'weetracker.com', 'techmoran.com',
               'itnewsafrica.com', 'nairametrics.com', 'businessdailyafrica.com', 'gadget.co.za',
               'jeuneafrique.com', 'financialafrik.com', 'agenceecofin.com', 'wearetech.africa'],
    'Middle East': ['wamda.com', 'magnitt.com', 'fintechnews.ae', 'zawya.com', 'arabianbusiness.com',
                    'gulfbusiness.com', 'thenationalnews.com', 'argaam.com'],
    'Asia': ['inc42.com', 'entrackr.com', 'medianama.com', 'e27.co', 'techinasia.com', 'dealstreetasia.com',
             'fintechnews.sg', 'kr-asia.com'],
    'Europe': ['sifted.eu', 'altfi.com', 'fintechnews.ch', 'uktech.news'],
    'Americas': ['labsnews.com', 'latamlist.com', 'bnamericas.com', 'paymentsdive.com', 'americanbanker.com',
                 'bankingdive.com'],
}
