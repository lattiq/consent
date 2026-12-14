#!/usr/bin/env python3
"""Validate consent notice and message templates.

Run: python3 -I backend/content/check.py   (stdlib only; exits 1 on any failure)

Checks
  1. Every language has every notice and message file (and no extras).
  2. Placeholders ({{name}}, {{#section}}, {{/section}}) match the English
     master exactly, as a multiset, in every file; no malformed braces.
  3. SMS messages fit a length budget per script, measured after replacing each
     placeholder with a worst-case sample value.
  4. Basic hygiene: no em dashes, no empty files, messages are one line,
     right-to-left languages are wrapped in a dir="rtl" container.
  5. TRANSLATIONS.md mentions every language code.
"""
import re
import sys
import unicodedata
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parent
LANGS = ["as", "bn", "brx", "doi", "gu", "hi", "kn", "ks", "kok", "mai", "ml",
         "mni", "mr", "ne", "or", "pa", "sa", "sat", "sd", "ta", "te", "ur"]
ALL = ["en"] + LANGS
RTL = {"ks", "sd", "ur"}
NOTICES = ["standard", "child", "legacy"]
EVENTS = ["consent_given", "consent_declined", "consent_changed", "consent_renewed",
          "withdrawal_effective", "expiry_reminder", "reconsent_needed"]

# Worst-case expansion used for SMS length (characters). The link is a full URL
# supplied by the sender; we do not shorten it.
SAMPLE = {"fiduciary_name": 20, "purpose_name": 20, "link": 24, "expiry_date": 11}
# Budget in characters after expansion. Latin text can use GSM-7 (160 per
# segment). Any other script forces UCS-2: 70 per single segment, 67 per
# segment when concatenated. Budget = 3 concatenated segments.
SMS_BUDGET = {"Latin": 160, "other": 201}

LABEL_KEYS = ["mandatory", "optional", "until_withdrawn", "days", "months", "years"]
COUNT_KEYS = {"days", "months", "years"}

PH = re.compile(r"\{\{[^{}]*\}\}")
errors = []


def err(msg):
    errors.append(msg)


def placeholders(text):
    found = PH.findall(text)
    stripped = PH.sub("", text)
    if "{{" in stripped or "}}" in stripped or "{" in stripped or "}" in stripped:
        return None
    return Counter(found)


def script_of(text):
    for ch in text:
        if ch.isalpha():
            if not unicodedata.name(ch, "").startswith("LATIN"):
                return "other"
    return "Latin"


def expand(text):
    def rep(m):
        name = m.group(0)[2:-2]
        return "x" * SAMPLE.get(name, 10)
    return PH.sub(rep, text)


def read(path):
    try:
        return path.read_text(encoding="utf-8")
    except OSError as e:
        err(f"cannot read {path.relative_to(ROOT)}: {e}")
        return None


def check_labels():
    text = read(ROOT / "labels.yaml")
    if text is None:
        return
    if "\u2014" in text or "\u2013" in text:
        err("labels.yaml: contains an em or en dash")
    data, lang = {}, None
    for i, line in enumerate(text.splitlines(), 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        m = re.fullmatch(r"([a-z]+):", line)
        if m:
            lang = m.group(1)
            if lang in data:
                err(f"labels.yaml:{i}: duplicate language `{lang}`")
            data[lang] = {}
            continue
        m = re.fullmatch(r'  ([a-z_]+): "([^"\\]*)"', line)
        if not m or lang is None:
            err(f"labels.yaml:{i}: unparseable line")
            continue
        if m.group(1) in data[lang]:
            err(f"labels.yaml:{i}: duplicate key `{m.group(1)}` in `{lang}`")
        data[lang][m.group(1)] = m.group(2)
    for lang in set(data) - set(ALL):
        err(f"labels.yaml: unexpected language `{lang}`")
    for lang in ALL:
        if lang not in data:
            err(f"labels.yaml: language `{lang}` missing")
            continue
        for k in LABEL_KEYS:
            v = data[lang].get(k)
            if v is None:
                err(f"labels.yaml: `{lang}` missing key `{k}`")
            elif not v.strip():
                err(f"labels.yaml: `{lang}.{k}` is empty")
            elif (k in COUNT_KEYS) != ("{{n}}" in v):
                err(f"labels.yaml: `{lang}.{k}` must {'contain' if k in COUNT_KEYS else 'not contain'} {{{{n}}}}")
        for k in set(data[lang]) - set(LABEL_KEYS):
            err(f"labels.yaml: `{lang}` has unexpected key `{k}`")


def main():
    # 1. completeness (and no extras)
    for kind, names, ext in (("notices", NOTICES, "md"), ("messages", EVENTS, "txt")):
        base = ROOT / kind
        present = sorted(p.name for p in base.iterdir() if p.is_dir()) if base.is_dir() else []
        for extra in set(present) - set(ALL):
            err(f"{kind}/{extra}: unexpected language directory")
        for lang in ALL:
            d = base / lang
            for n in names:
                if not (d / f"{n}.{ext}").is_file():
                    err(f"{kind}/{lang}/{n}.{ext}: missing")
            if d.is_dir():
                for f in d.iterdir():
                    if f.stem not in names:
                        err(f"{kind}/{lang}/{f.name}: unexpected file")

    # 2-4. per-file checks against English master
    for kind, names, ext in (("notices", NOTICES, "md"), ("messages", EVENTS, "txt")):
        for n in names:
            master_text = read(ROOT / kind / "en" / f"{n}.{ext}")
            if master_text is None:
                continue
            master = placeholders(master_text)
            if master is None:
                err(f"{kind}/en/{n}.{ext}: malformed braces in master")
                continue
            for lang in ALL:
                p = ROOT / kind / lang / f"{n}.{ext}"
                rel = f"{kind}/{lang}/{n}.{ext}"
                if not p.is_file():
                    continue
                text = read(p)
                if text is None:
                    continue
                if not text.strip():
                    err(f"{rel}: empty")
                    continue
                if "—" in text or "–" in text:
                    err(f"{rel}: contains an em or en dash")
                got = placeholders(text)
                if got is None:
                    err(f"{rel}: malformed braces")
                elif got != master:
                    miss = master - got
                    extra = got - master
                    err(f"{rel}: placeholders differ from en (missing {dict(miss)}, extra {dict(extra)})")
                if lang in RTL and kind == "notices" and 'dir="rtl"' not in text:
                    err(f"{rel}: RTL language without dir=\"rtl\" container")
                if lang not in RTL and 'dir="rtl"' in text:
                    err(f"{rel}: dir=\"rtl\" on a left-to-right language")
                if kind == "messages":
                    body = text.rstrip("\n")
                    if "\n" in body:
                        err(f"{rel}: message must be a single line")
                    length = len(expand(body))
                    budget = SMS_BUDGET[script_of(body)]
                    if length > budget:
                        err(f"{rel}: SMS length {length} > budget {budget} ({script_of(body)})")

    # 5. TRANSLATIONS.md covers every language
    tr = read(ROOT / "TRANSLATIONS.md")
    if tr is None:
        err("TRANSLATIONS.md: missing")
    else:
        for lang in ALL:
            if not re.search(r"`%s`" % re.escape(lang), tr):
                err(f"TRANSLATIONS.md: language `{lang}` not listed")

    # 6. labels.yaml (flat two-level YAML, strict hand parser)
    check_labels()

    if errors:
        for e in errors:
            print("FAIL", e)
        print(f"\n{len(errors)} problem(s)")
        return 1
    print(f"OK: {len(ALL)} languages, {len(NOTICES)} notices and {len(EVENTS)} messages each "
          f"({len(ALL) * (len(NOTICES) + len(EVENTS))} files); placeholders match en; SMS within budget")
    return 0


if __name__ == "__main__":
    sys.exit(main())
