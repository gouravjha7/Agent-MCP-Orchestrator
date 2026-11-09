#!/usr/bin/env python3
"""Industry Radar signal fetcher: a standalone Python port of the n8n Tavily workflow (mcp/n8n-fintech-v2).

Same tools and output shape as the n8n release: signal_scan, source_scan, fetch_document and list_scopes.
Reference data comes from fintech_taxonomy.py. Retrieval only: classification, the ICP gate, scoring and
routing belong downstream. Results are untrusted web content.

    python3 scripts/fintech_radar.py signal_scan --signal mno_fintech_subsidiary --hours 168 --brief
    python3 scripts/fintech_radar.py source_scan --source-type central_bank --signal cbdc_preparation
    python3 scripts/fintech_radar.py fetch_document --url https://example.com/report.pdf
    python3 scripts/fintech_radar.py list_scopes --continent Africa

As a library (with scripts/ on sys.path):

    from fintech_radar import Radar
    result = Radar().signal_scan('digital_bank_license', hours=168)
"""
from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import sys
import unicodedata
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
from email.utils import parsedate_to_datetime
from pathlib import Path
from typing import Any, Callable, Optional
from urllib.error import HTTPError, URLError
from urllib.parse import unquote
from urllib.request import Request, urlopen

import fintech_taxonomy as tx

ROOT = Path(__file__).resolve().parents[1]
SEARCH_URL = 'https://api.tavily.com/search'
EXTRACT_URL = 'https://api.tavily.com/extract'
DOCUMENT_LIMIT = 25000
WINDOW_NOTE = 'Applied to dated coverage passes; portal pages are usually undated and returned for change detection.'
EMBARGO_POLICY = ('Searches are worldwide. Results whose headline countries, or all mentioned countries, are embargoed are dropped; '
                  'passing mentions are kept and flagged mentions_embargoed_country. Results only about occupied Ukrainian territory are dropped. '
                  'Kyrgyzstan is flagged no_hw_delivery.')


class RadarError(ValueError):
    """Invalid tool input, such as an unknown signal. The message is safe to show to callers."""


# Text helpers mirror the n8n Code nodes so both implementations tag and hash identically.
def _text(value: Any) -> str:
    return re.sub(r'\s+', ' ', value).strip() if isinstance(value, str) else ''


def _key(value: Any) -> str:
    folded = re.sub('[̀-ͯ]', '', unicodedata.normalize('NFD', _text(value)))
    return folded.lower().replace('’', "'")


def _sha256(value: str) -> str:
    return hashlib.sha256(value.encode('utf-8')).hexdigest()


def _js_round(value: float) -> int:
    return math.floor(value + 0.5)


def _iso(moment: datetime) -> str:
    moment = moment.astimezone(timezone.utc)
    return moment.strftime('%Y-%m-%dT%H:%M:%S.') + f'{moment.microsecond // 1000:03d}Z'


def _parse_date(value: Any) -> Optional[datetime]:
    if not value or not isinstance(value, str):
        return None
    try:
        parsed = parsedate_to_datetime(value)
    except (TypeError, ValueError, IndexError):
        try:
            parsed = datetime.fromisoformat(value.replace('Z', '+00:00'))
        except ValueError:
            return None
    return parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)


def _names(item: dict) -> list[str]:
    return [n for n in [item.get('name'), item.get('fr'), item.get('ar'), *(item.get('aliases') or [])] if n]


ARABIC = re.compile('[؀-ۿ]')
NON_WORD = r'[\W_]'
PLACES = [{'country': c, 'region': r, 'continent': k} for k in tx.TAXONOMY for r in k['regions'] for c in r['countries']]


def _boundary(name: str) -> re.Pattern:
    return re.compile(f'(^|{NON_WORD}){re.escape(name)}(?=$|{NON_WORD})')


def _arabic_boundary(name: str) -> re.Pattern:
    # Allow attached prefixes (al-, bi-, wa-, li-, fa-, ka-) but require a letter boundary after the name.
    stem = re.escape(re.sub('^ال', '', name))
    return re.compile('(^|[^؀-ۿ]|[وبلفك]|ال)' + stem + '(?=$|[^؀-ۿ])')


def _detectors() -> list[tuple[dict, re.Pattern]]:
    items = []
    for place in PLACES:
        for name in [*_names(place['country']), *(place['country'].get('detect') or [])]:
            keyed, arabic = _key(name), bool(ARABIC.search(name))
            if len(keyed) > 2 or arabic:
                items.append((place, keyed, arabic))
    items.sort(key=lambda item: -len(item[1]))
    return [(place, _arabic_boundary(keyed) if arabic else _boundary(keyed)) for place, keyed, arabic in items]


DETECTORS = _detectors()
BRAND_DETECTORS = [(brand, _boundary(_key(alias))) for brand in tx.BRANDS for alias in [brand['name'], *brand['aliases']]]
NEGATIVE = {name: re.compile(pattern, re.ASCII) for name, pattern in tx.NEGATIVE_PATTERNS.items()}
NEGATIVE_UNLESS = re.compile(tx.NEGATIVE_UNLESS, re.ASCII)
BUYERS = {name: re.compile(pattern, re.ASCII) for name, pattern in tx.BUYER_PATTERNS.items()}


def _geo(place: dict) -> dict:
    return {'country': place['country']['name'], 'region': place['region']['name'],
            'continent': place['continent']['name'], 'sales_region': place['continent']['sales_region']}


def detect_countries(value: str) -> list[dict]:
    """Countries mentioned in value, ordered by first mention, each with region, continent, sales region and flags."""
    haystack, found = _key(value), {}
    for place, pattern in DETECTORS:
        hit = pattern.search(haystack)
        if not hit:
            continue
        index = hit.start() + len(hit.group(1))
        haystack = pattern.sub(lambda m: m.group(1) + ' ' * (len(m.group(0)) - len(m.group(1))), haystack)
        name = place['country']['name']
        if name not in found or index < found[name][1]:
            found[name] = (place, index)
    ordered = sorted(found.values(), key=lambda item: item[1])
    return [{**_geo(place), 'flags': list(place['country']['flags'])} for place, _ in ordered]


def detect_brands(value: str) -> list[dict]:
    haystack, found = _key(value), {}
    for brand, pattern in BRAND_DETECTORS:
        if brand['name'] in found or not pattern.search(haystack):
            continue
        place = next((p for p in PLACES if p['country']['name'] == brand['country']), None) if brand['country'] else None
        continent = place['continent'] if place else next((c for c in tx.TAXONOMY if c['name'] == brand['continent']), None)
        home = None
        if continent:
            home = {'country': place['country']['name'] if place else None, 'region': place['region']['name'] if place else None,
                    'continent': continent['name'], 'sales_region': continent['sales_region']}
        found[brand['name']] = {'name': brand['name'], 'type': brand['type'], 'home': home}
    return list(found.values())


def detect_language(value: str) -> str:
    sample = str(value)[:4000]
    if len(ARABIC.findall(sample)) > 20:
        return 'ar'
    lowered = sample.lower()
    french = len(re.findall(r'(^|\s)(le|la|les|des|du|une|pour|dans|avec|est|sur|aux)(?=\s)', lowered))
    english = len(re.findall(r'(^|\s)(the|and|of|to|for|with|is|on|in|by)(?=\s)', lowered))
    if french > 3 and french > english:
        return 'fr'
    return 'en' if english > 0 else 'unknown'


def _geography(detected: list[dict]) -> tuple[list[dict], list[str]]:
    places = [{k: v for k, v in p.items() if k != 'flags'} for p in detected if 'embargo' not in p['flags']]
    flags = list(dict.fromkeys(f for p in detected for f in p['flags'] if f != 'embargo'))
    if any('embargo' in p['flags'] for p in detected):
        flags.append('mentions_embargoed_country')
    return places, flags


def _failure(status: Optional[int], body: Any) -> str:
    detail = body.get('detail') if isinstance(body, dict) else None
    if isinstance(detail, str):
        message = detail
    elif isinstance(detail, dict) and detail.get('error'):
        message = detail['error']
    else:
        message = 'request failed'
    return f'Tavily returned HTTP {status or "error"}: {str(message)[:300]}'


# A transport takes (url, body) and returns (status_code, parsed_json_body); status None means no response.
Transport = Callable[[str, dict], 'tuple[Optional[int], Any]']


def load_api_key() -> str:
    key = os.environ.get('TAVILY_API_KEY', '').strip()
    if not key and (ROOT / '.env').exists():
        for line in (ROOT / '.env').read_text().splitlines():
            if line.startswith('TAVILY_API_KEY='):
                key = line.split('=', 1)[1].strip().strip('"\'')
    if not key:
        raise RadarError('TAVILY_API_KEY is not set in the environment or .env.')
    return key


def tavily_transport(api_key: str, timeout: float = 25) -> Transport:
    def post(url: str, body: dict) -> tuple[Optional[int], Any]:
        request = Request(url, data=json.dumps(body).encode(), method='POST',
                          headers={'Authorization': 'Bearer ' + api_key, 'Content-Type': 'application/json'})
        try:
            with urlopen(request, timeout=timeout) as response:
                return response.status, json.loads(response.read() or b'{}')
        except HTTPError as error:
            try:
                return error.code, json.loads(error.read() or b'{}')
            except ValueError:
                return error.code, {}
        except (URLError, TimeoutError, ValueError, OSError):
            return None, {}
    return post


class Radar:
    def __init__(self, transport: Optional[Transport] = None, now: Optional[Callable[[], datetime]] = None):
        self._transport = transport
        self._now = now or (lambda: datetime.now(timezone.utc))

    @property
    def transport(self) -> Transport:
        if self._transport is None:
            self._transport = tavily_transport(load_api_key())
        return self._transport

    # ---- request building -------------------------------------------------------------------
    @staticmethod
    def _pick(table: dict, value: Any, label: str, required: bool) -> Optional[dict]:
        wanted = re.sub(r'[\s-]+', '_', _key(value))
        if not wanted:
            if required:
                raise RadarError(f'{label} is required. Call list_scopes for valid values.')
            return None
        for id_, entry in table.items():
            if id_ == wanted or re.sub(r'[\s-]+', '_', _key(entry['name'])) == wanted:
                return {'id': id_, **entry}
        raise RadarError(f'Unknown {label} "{_text(value)}". Call list_scopes for valid values.')

    @staticmethod
    def _number(value: Any, low: int, high: int, fallback: int) -> int:
        try:
            number = float(value)
        except (TypeError, ValueError):
            return fallback
        if not math.isfinite(number):
            return fallback
        rounded = _js_round(number)
        return min(max(rounded, low), high) if rounded > 0 else fallback

    def build_requests(self, tool: str, signal: Any = '', source_type: Any = '', company: Any = '', query: Any = '',
                       hours: Any = 0, language: Any = '', max_results: Any = 0) -> list[dict]:
        if tool not in ('signal_scan', 'source_scan'):
            raise RadarError('Unknown tool ' + str(tool))
        picked = self._pick(tx.SIGNALS, signal, 'signal', tool == 'signal_scan')
        source = self._pick(tx.SOURCES, source_type, 'source_type', True) if tool == 'source_scan' else None
        company, extra = _text(company)[:120], _text(query)[:150]
        hours = self._number(hours, 1, 720, 48)
        count = self._number(max_results, 1, 20, 10)
        requested = _key(language) or 'all'
        if requested in ('all', 'auto'):
            languages = ['en', 'fr', 'ar']
        elif requested in ('en', 'fr', 'ar'):
            languages = [requested]
        else:
            raise RadarError('language must be all, en, fr or ar. Call list_scopes for valid values.')
        domain_sets = {
            'press': list(dict.fromkeys(d for group in tx.PRESS.values() for d in group)),
            'central_bank': list(dict.fromkeys(d for p in PLACES if 'embargo' not in p['country']['flags'] for d in p['country']['cb'])),
        }
        since = self._now() - timedelta(hours=hours)
        meta = {'tool': tool, 'hours': hours, 'count': count, 'since': _iso(since), 'company': company or None, 'languages': languages,
                'signal': {'id': picked['id'], 'name': picked['name'], 'bucket': picked['bucket'], 'approved': picked['approved']} if picked else None,
                'source_type': source['id'] if source else None}
        requests = []
        for pass_ in (source['passes'] if source else tx.SIGNAL_PASS):
            for lang in languages:
                domains = domain_sets[source['domains']] if pass_.get('domains') else []
                if source:
                    subject = [source['short'][lang], picked[lang]] if picked else [source[lang]]
                else:
                    subject = [picked[lang]]
                parts = [p for p in [*subject, f'"{company}"' if company else '', extra] if p]
                body = {'query': ' '.join(parts)[:400], 'topic': pass_['topic'], 'search_depth': pass_['depth'], 'max_results': max(count, 10)}
                if pass_['dated']:
                    body['start_date'] = _iso(since)[:10]
                if domains:
                    body['include_domains'] = domains[:300]
                requests.append({'endpoint': SEARCH_URL, 'body': body, 'language': lang, 'pass': pass_['kind'], 'dated': pass_['dated'], 'meta': meta})
        return requests

    def _send(self, requests: list[dict]) -> list[tuple[Optional[int], Any]]:
        with ThreadPoolExecutor(max_workers=min(6, len(requests))) as pool:
            return list(pool.map(lambda r: self.transport(r['endpoint'], r['body']), requests))

    # ---- result shaping ---------------------------------------------------------------------
    def format_results(self, requests: list[dict], responses: list[tuple[Optional[int], Any]]) -> dict:
        meta = requests[0]['meta']
        since = _parse_date(meta['since'])
        seen: dict[str, dict] = {}
        queries = []
        excluded = {'outside_window': 0, 'embargo': 0, 'occupied_ukraine': 0}
        for build, (status, body) in zip(requests, responses):
            query = {'pass': build['pass'], 'language': build['language'], 'query': build['body']['query'], 'dated': build['dated']}
            queries.append(query)
            if status != 200:
                query['error'] = _failure(status, body)
                continue
            items = (body or {}).get('results') or []
            query['results'] = len(items)
            for position, item in enumerate(items):
                url = str(item.get('url') or '')
                if not url:
                    continue
                # Reciprocal rank fusion: Tavily scores are not comparable across queries in different languages.
                fused = 1 / (60 + position + 1)
                canonical = re.sub(r'[?&]+$', '', re.sub(r'([?&])utm_[^=&]*=[^&]*', r'\1', re.sub(r'#.*$', '', url)))
                id_ = _sha256(canonical)
                if id_ in seen:
                    seen[id_]['matched_languages'].append(build['language'])
                    seen[id_]['fused'] += fused
                    continue
                published_at = _parse_date(item.get('published_date'))
                if build['dated'] and published_at and published_at < since:
                    excluded['outside_window'] += 1
                    continue
                title = _text(str(item.get('title') or ''))[:300]
                snippet = _text(str(item.get('content') or ''))[:800]
                try:
                    decoded = unquote(url, errors='strict')
                except UnicodeDecodeError:
                    decoded = url
                detected = detect_countries(f"{title} {snippet} {re.sub(r'[-_/]+', ' ', decoded)}")
                # Drop stories about embargoed countries: every headline country, or every mentioned country, is embargoed.
                headline = detect_countries(title)
                if any(places and all('embargo' in p['flags'] for p in places) for places in (headline, detected)):
                    excluded['embargo'] += 1
                    continue
                places, flags = _geography(detected)
                host = re.match(r'^https?://([^/?#]+)', url, re.I)
                domain = re.sub(r'^www\.', '', host.group(1).lower()) if host else ''
                text_key = _key(f'{title} {snippet}')
                if any(term in text_key for term in tx.OCCUPIED_UKRAINE):
                    if all(p['country'] == 'Ukraine' for p in places):
                        excluded['occupied_ukraine'] += 1
                        continue
                    flags.append('occupied_ukraine_review')
                negatives = [n for n, p in NEGATIVE.items() if p.search(text_key)]
                negatives = [n for n in negatives if n != 'card_issuing_only' or not NEGATIVE_UNLESS.search(text_key)]
                buyers = [n for n, p in BUYERS.items() if p.search(text_key)]
                if any(domain == d or domain.endswith('.' + d) for d in tx.CRYPTO_DOMAINS) and 'crypto_trading' not in negatives:
                    negatives.append('crypto_trading')
                companies = detect_brands(f'{title} {snippet}')
                brand_places = [c['home'] for c in companies if c['home']]
                markets = places or brand_places
                priority = any(m['continent'] in tx.PRIORITY_MARKETS['continents'] or m['region'] in tx.PRIORITY_MARKETS['regions'] for m in markets)
                mature = not priority and bool(markets) and all(
                    m['country'] in tx.MATURE_MARKETS['countries'] or m['region'] in tx.MATURE_MARKETS['regions'] for m in markets)
                published = _iso(published_at) if published_at else None
                score = item.get('score')
                signal = meta['signal']
                seen[id_] = {
                    'item_id': id_, 'content_hash': _sha256('\n'.join([title, snippet, published or ''])), 'url': url, 'domain': domain,
                    'title': title, 'snippet': snippet, 'published_date': published, 'language': detect_language(f'{title} {snippet}'),
                    'matched_languages': [build['language']], 'pass': build['pass'],
                    'signal': signal['id'] if signal else None, 'source_type': meta['source_type'],
                    'geo': (places or brand_places or [None])[0], 'detected_countries': places, 'companies_detected': companies,
                    'priority_market': priority, 'mature_market': mature,
                    'signal_bucket': signal['bucket'] if signal else None, 'high_value': bool(signal and signal['bucket']),
                    'buyer_types': buyers, 'negative_signals': negatives,
                    'company_mentioned': (_key(meta['company']) in text_key) if meta['company'] else None,
                    'relevance': _js_round(score * 100) / 100 if isinstance(score, (int, float)) and not isinstance(score, bool) else None,
                    'fused': fused, 'flags': flags,
                }

        # Tiers: company match, then priority market, then neutral, then mature-market or negative-signal stories.
        def tier(item: dict) -> int:
            return (4 if item['company_mentioned'] else 0) + (2 if item['priority_market'] else 0) \
                - (1 if item['mature_market'] else 0) - (2 if item['negative_signals'] else 0)
        ranked = sorted(seen.values(), key=lambda i: i['published_date'] or '', reverse=True)
        ranked = sorted(ranked, key=lambda i: i['fused'], reverse=True)
        ranked = sorted(ranked, key=tier, reverse=True)
        results = [{'rank': index + 1, **{k: v for k, v in item.items() if k != 'fused'}} for index, item in enumerate(ranked[:meta['count']])]
        return {'source': 'tavily', 'tool': meta['tool'], 'retrieved_at': _iso(self._now()), 'coverage': 'worldwide',
                'window': {'hours': meta['hours'], 'since': meta['since'], 'note': WINDOW_NOTE},
                'signal': meta['signal'], 'source_type': meta['source_type'], 'company': meta['company'], 'languages': meta['languages'],
                'queries': queries, 'excluded': excluded, 'candidates': len(ranked), 'result_count': len(results), 'results': results}

    # ---- tools ------------------------------------------------------------------------------
    def signal_scan(self, signal: str, company: str = '', query: str = '', hours: int = 48, language: str = 'all', max_results: int = 10) -> dict:
        requests = self.build_requests('signal_scan', signal=signal, company=company, query=query, hours=hours, language=language, max_results=max_results)
        return self.format_results(requests, self._send(requests))

    def source_scan(self, source_type: str, signal: str = '', company: str = '', query: str = '', hours: int = 48,
                    language: str = 'all', max_results: int = 10) -> dict:
        requests = self.build_requests('source_scan', signal=signal, source_type=source_type, company=company, query=query,
                                       hours=hours, language=language, max_results=max_results)
        return self.format_results(requests, self._send(requests))

    def fetch_document(self, url: str) -> dict:
        url = _text(url)
        if not re.fullmatch(r'https?://[^\s/@?#]+([/?#]\S*)?', url, re.I) or len(url) > 2048:
            raise RadarError('url must be an absolute http(s) URL without credentials.')
        status, body = self.transport(EXTRACT_URL, {'urls': [url], 'extract_depth': 'basic', 'format': 'text'})
        base = {'source': 'tavily', 'tool': 'fetch_document', 'url': url}
        if status != 200:
            return {**base, 'error': _failure(status, body)}
        result = ((body or {}).get('results') or [None])[0]
        if not result:
            failed = ((body or {}).get('failed_results') or [{}])[0]
            return {**base, 'error': 'Could not extract the document: ' + str(failed.get('error') or 'no content')[:300]}
        content = str(result.get('raw_content') or '')
        final_url = str(result.get('url') or url)
        places, flags = _geography(detect_countries(content[:20000]))
        return {'source': 'tavily', 'tool': 'fetch_document', 'retrieved_at': _iso(self._now()), 'url': final_url,
                'item_id': _sha256(final_url), 'content_hash': _sha256(content), 'language': detect_language(content),
                'geo': places[0] if places else None, 'detected_countries': places, 'flags': flags, 'content_length': len(content),
                'truncated': len(content) > DOCUMENT_LIMIT, 'content': content[:DOCUMENT_LIMIT]}

    @staticmethod
    def list_scopes(continent: str = '', region: str = '') -> dict:
        continents = [c for c in tx.TAXONOMY if not _text(continent) or any(_key(n) == _key(continent) for n in _names(c))]
        shaped = []
        for c in continents:
            regions = [{'region': r['name'], 'countries': [{'country': k['name'], 'languages': k['langs'], 'central_bank_domains': k['cb'],
                                                            'flags': k['flags'], 'tavily_country_filter': bool(k['tavily'])} for k in r['countries']]}
                       for r in c['regions'] if not _text(region) or any(_key(n) == _key(region) for n in _names(r))]
            if regions:
                shaped.append({'continent': c['name'], 'sales_region': c['sales_region'], 'regions': regions})
        if not shaped:
            raise RadarError('No continent or region matches; omit both to list everything.')
        return {'continents': shaped,
                'signals': [{'id': id_, 'name': s['name'], 'approved_signal': s['approved'], 'high_value_bucket': s['bucket']} for id_, s in tx.SIGNALS.items()],
                'source_types': [{'id': id_, 'name': s['name'], 'passes': [p['kind'] for p in s['passes']]} for id_, s in tx.SOURCES.items()],
                'languages': ['all', 'en', 'fr', 'ar'], 'defaults': {'hours': 48, 'max_results': 10, 'language': 'all'},
                'embargo_policy': EMBARGO_POLICY}


def _brief(result: dict) -> str:
    if 'results' not in result:
        return json.dumps(result, ensure_ascii=False, indent=2)
    lines = [f"{result['tool']} {(result['signal'] or {}).get('id') or result['source_type']}: {result['result_count']} of "
             f"{result['candidates']} candidates, excluded {result['excluded']}"]
    lines += [f"  query[{q['pass']}/{q['language']}] {q.get('error') or q.get('results')}" for q in result['queries']]
    for r in result['results']:
        geo = r['geo'] or {}
        tags = [t for t in ['priority' if r['priority_market'] else '', 'mature' if r['mature_market'] else '', *r['negative_signals']] if t]
        companies = ', '.join(c['name'] for c in r['companies_detected'])
        lines.append(f"{r['rank']:>2}. {(r['published_date'] or 'undated')[:10]}  {r['title']}")
        lines.append(f"    {r['url']}")
        lines.append(f"    geo: {geo.get('country') or '-'} / {geo.get('region') or '-'} / {geo.get('continent') or '-'}"
                     f"{'  companies: ' + companies if companies else ''}{'  [' + ', '.join(tags) + ']' if tags else ''}")
    return '\n'.join(lines)


def main(argv: Optional[list[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    tools = parser.add_subparsers(dest='tool', required=True)
    for name in ('signal_scan', 'source_scan'):
        sub = tools.add_parser(name)
        if name == 'source_scan':
            sub.add_argument('--source-type', required=True, choices=list(tx.SOURCES))
        sub.add_argument('--signal', required=name == 'signal_scan', default='', help='Signal id; see list_scopes')
        sub.add_argument('--company', default='')
        sub.add_argument('--query', default='', help='Extra keywords')
        sub.add_argument('--hours', type=int, default=48)
        sub.add_argument('--language', default='all', choices=['all', 'en', 'fr', 'ar'])
        sub.add_argument('--max-results', type=int, default=10)
        sub.add_argument('--brief', action='store_true', help='Readable summary instead of JSON')
    fetch = tools.add_parser('fetch_document')
    fetch.add_argument('--url', required=True)
    scopes = tools.add_parser('list_scopes')
    scopes.add_argument('--continent', default='')
    scopes.add_argument('--region', default='')
    args = parser.parse_args(argv)
    radar = Radar()
    try:
        if args.tool == 'signal_scan':
            result = radar.signal_scan(args.signal, args.company, args.query, args.hours, args.language, args.max_results)
        elif args.tool == 'source_scan':
            result = radar.source_scan(args.source_type, args.signal, args.company, args.query, args.hours, args.language, args.max_results)
        elif args.tool == 'fetch_document':
            result = radar.fetch_document(args.url)
        else:
            result = radar.list_scopes(args.continent, args.region)
    except RadarError as error:
        print(f'Error: {error}', file=sys.stderr)
        return 1
    print(_brief(result) if getattr(args, 'brief', False) else json.dumps(result, ensure_ascii=False, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
