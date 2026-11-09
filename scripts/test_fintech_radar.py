"""Offline checks for the Industry Radar fetcher: python3 -m unittest discover -s scripts -p 'test_fintech*.py'."""

import json
import unittest
from datetime import datetime, timezone
from pathlib import Path

import fintech_radar as fr
import fintech_taxonomy as tx

NOW = datetime(2026, 10, 20, 19, 30, tzinfo=timezone.utc)
FRESH = 'Tue, 20 Oct 2026 08:00:00 GMT'


def item(title, content='', url=None, date=FRESH, score=0.5):
    return {'url': url or f'https://news.example/{abs(hash(title)) % 10**8}', 'title': title, 'content': content,
            'published_date': date, 'score': score}


class FakeTavily:
    def __init__(self, *responses):
        self.responses = list(responses)
        self.calls = []

    def __call__(self, url, body):
        self.calls.append((url, body))
        return self.responses.pop(0) if self.responses else (200, {'results': []})


def scan(*responses, **kwargs):
    radar = fr.Radar(transport=FakeTavily(*responses), now=lambda: NOW)
    return radar.signal_scan(kwargs.pop('signal', 'mno_fintech_subsidiary'), **kwargs), radar.transport


class Requests(unittest.TestCase):
    def test_signal_scan_is_worldwide_in_three_languages(self):
        requests = fr.Radar(now=lambda: NOW).build_requests('signal_scan', signal='digital_bank_license', company='Telebirr', hours=48)
        self.assertEqual([r['language'] for r in requests], ['en', 'fr', 'ar'])
        for request in requests:
            body = request['body']
            self.assertEqual((body['topic'], body['start_date'], body['max_results']), ('news', '2026-10-18', 10))
            self.assertIn('"Telebirr"', body['query'])
            self.assertNotIn('country', body)
            self.assertNotIn('exclude_domains', body)

    def test_central_bank_scan_has_undated_portal_pass_and_dated_coverage(self):
        requests = fr.Radar(now=lambda: NOW).build_requests('source_scan', source_type='central_bank', language='en')
        portal, coverage = requests
        self.assertEqual(portal['pass'], 'portal')
        self.assertNotIn('start_date', portal['body'])
        self.assertIn('bkam.ma', portal['body']['include_domains'])
        self.assertEqual((coverage['pass'], coverage['body']['topic']), ('coverage', 'news'))

    def test_invalid_inputs_are_rejected_before_any_search(self):
        radar = fr.Radar(transport=FakeTavily(), now=lambda: NOW)
        for call in (lambda: radar.signal_scan('crypto'), lambda: radar.signal_scan('wallet_launch', language='de'),
                     lambda: radar.fetch_document('file:///etc/passwd')):
            with self.assertRaises(fr.RadarError):
                call()
        self.assertEqual(radar.transport.calls, [])


class Results(unittest.TestCase):
    def test_embargo_drops_stories_about_embargoed_countries_but_keeps_passing_mentions(self):
        result, _ = scan((200, {'results': [
            item("Russia's central bank gives Sberbank licence", 'Sberbank is also active in the UAE'),
            item('MTN exits Iran, grows wallet in Nigeria and Ghana'),
            item('Fighting near Donetsk disrupts payments in occupied territories of Ukraine'),
        ]}), language='en')
        self.assertEqual(result['excluded'], {'outside_window': 0, 'embargo': 1, 'occupied_ukraine': 1})
        [kept] = result['results']
        self.assertEqual(kept['geo']['country'], 'Nigeria')
        self.assertIn('mentions_embargoed_country', kept['flags'])
        self.assertNotIn('Iran', [c['country'] for c in kept['detected_countries']])

    def test_geography_brands_and_negative_signals(self):
        result, _ = scan((200, {'results': [
            item('Airtel Money prices LSE listing at $7bn'),
            item('دعم جديد لليمن والمغرب'),
            item('مركز دبي المالي العالمي يطلق خدمة'),
            item('Opérateur télécom sénégalais filialise son activité mobile money'),
            item('Revolut wins Gibraltar crypto license to expand wallet'),
            item('Apple Pay adds new feature for US shoppers in the United States'),
        ]}), language='en', max_results=20)
        def by(prefix):
            return next(r for r in result['results'] if r['title'].startswith(prefix))

        airtel = by('Airtel Money')
        self.assertEqual((airtel['geo']['continent'], airtel['priority_market'], airtel['signal_bucket']), ('Africa', True, 'mno_carve_out'))
        self.assertEqual(airtel['companies_detected'][0]['type'], 'mno_fintech')
        self.assertEqual([c['country'] for c in by('دعم جديد لليم')['detected_countries']], ['Yemen', 'Morocco'])
        self.assertNotIn('Mali', [c['country'] for c in by('مركز دبي الما')['detected_countries']])
        self.assertTrue(by('Opérateur té')['priority_market'])
        self.assertIn('telco', by('Opérateur té')['buyer_types'])
        self.assertIn('crypto_trading', by('Revolut wins')['negative_signals'])
        self.assertTrue(by('Apple Pay ad')['mature_market'])
        self.assertGreater(result['results'].index(by('Apple Pay ad')), result['results'].index(airtel))

    def test_merges_languages_caps_results_and_puts_company_first(self):
        english = [item(f'Story {n} in Kenya', url=f'https://news.example/{n}') for n in range(12)]
        french = [item('Story 3 in Kenya', url='https://news.example/3?utm_source=feed'), item('Telebirr expands in Ethiopia', 'Telebirr')]
        old = [item('Old story in Kenya', date='Mon, 01 Jan 2024 00:00:00 GMT')]
        result, tavily = scan((200, {'results': english + old}), (200, {'results': french}), (400, {'detail': {'error': 'Invalid country.'}}),
                              company='Telebirr', signal='wallet_launch')
        self.assertEqual(len(tavily.calls), 3)
        self.assertEqual((result['result_count'], result['candidates']), (10, 13))
        self.assertEqual(result['results'][0]['title'], 'Telebirr expands in Ethiopia')
        merged = next(r for r in result['results'] if r['url'] == 'https://news.example/3')
        self.assertEqual(merged['matched_languages'], ['en', 'fr'])
        self.assertEqual(result['excluded']['outside_window'], 1)
        self.assertEqual(result['queries'][2]['error'], 'Tavily returned HTTP 400: Invalid country.')

    def test_fetch_document_truncates_and_hashes_full_content(self):
        content = "La Banque Centrale du Sénégal publie une instruction pour les paiements " * 500
        radar = fr.Radar(transport=FakeTavily((200, {'results': [{'url': 'https://www.bceao.int/doc.pdf', 'raw_content': content}]})), now=lambda: NOW)
        doc = radar.fetch_document('https://www.bceao.int/doc.pdf')
        self.assertEqual((doc['language'], doc['truncated'], len(doc['content'])), ('fr', True, fr.DOCUMENT_LIMIT))
        self.assertEqual(doc['content_hash'], fr._sha256(content))
        self.assertEqual(doc['geo']['country'], 'Senegal')


class Reference(unittest.TestCase):
    def test_scopes_list_fourteen_approved_signals_and_partner_co_sell(self):
        scopes = fr.Radar.list_scopes()
        approved = [s for s in scopes['signals'] if s['approved_signal']]
        self.assertEqual(len(approved), 14)
        self.assertIn('partner_co_sell', [s['id'] for s in scopes['signals'] if not s['approved_signal']])
        self.assertEqual([c['continent'] for c in fr.Radar.list_scopes(region='GCC')['continents']], ['Middle East'])

    def test_generated_n8n_workflow_embeds_current_taxonomy(self):
        workflows = json.loads((fr.ROOT / 'deploy/n8n/workflows/fintech-v2.json').read_text())
        build = next(n for n in workflows[0]['nodes'] if n['name'] == 'Build Request')['parameters']['jsCode']
        data = json.loads(build[len('const T = '):build.index(';\nconst text')])
        self.assertEqual(data['signals'], tx.SIGNALS, 'Run scripts/n8n-fintech-workflows.py after editing fintech_taxonomy.py')
        self.assertEqual(data['continents'], tx.TAXONOMY, 'Run scripts/n8n-fintech-workflows.py after editing fintech_taxonomy.py')


if __name__ == '__main__':
    unittest.main()
