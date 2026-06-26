#!/usr/bin/env python3
"""Generate Go WBXML token tables from [MS-ASWBXML] extracted text.

Source of truth: docs/Exchange_ActiveSync_Documentation/[MS-ASWBXML].pdf,
text-extracted via `mutool draw -F txt`. Each code page section lists rows of
(Tag name, Token, Protocol versions). We parse those triples and emit Go.
"""
import re
import sys

TXT = "/tmp/aswbxml.txt"

# Code page names in order 0..25, transcribed from the spec's code-page list
# (section 2.1.2.1) and verified against the extracted text.
PAGE_NAMES = [
    "AirSync", "Contacts", "Email", "AirNotify", "Calendar", "Move",
    "GetItemEstimate", "FolderHierarchy", "MeetingResponse", "Tasks",
    "ResolveRecipients", "ValidateCert", "Contacts2", "Ping", "Provision",
    "Search", "Gal", "AirSyncBase", "Settings", "DocumentLibrary",
    "ItemOperations", "ComposeMail", "Email2", "Notes", "RightsManagement",
    "Find",
]

NOISE = re.compile(
    r"^(Tag name|Token|Protocol versions|\d+ */ *\d+|\[MS-ASWBXML\].*|"
    r"Exchange ActiveSync.*|Copyright .*|Release:.*|The tags and tokens.*|"
    r"versions that support.*|ASHTTP\].*|details about.*)$"
)
TOKEN = re.compile(r"^0x([0-9A-Fa-f]{1,2})$")
MARKER = re.compile(r"code page (\d+) (are listed|is no longer)")


def main():
    with open(TXT, encoding="utf-8") as fh:
        lines = [ln.rstrip("\n") for ln in fh]

    # Find section start line for each code page.
    starts = {}
    order = []
    for i, ln in enumerate(lines):
        m = MARKER.search(ln)
        if m:
            page = int(m.group(1))
            if page not in starts:
                starts[page] = i
                order.append(page)

    pages = []  # (page, name, [(token, tagname)])
    for idx, page in enumerate(order):
        begin = starts[page]
        end = starts[order[idx + 1]] if idx + 1 < len(order) else len(lines)
        # Filtered, non-empty content lines within this section.
        content = []
        for ln in lines[begin + 1:end]:
            s = ln.strip()
            if not s or NOISE.match(s):
                continue
            content.append(s)
        rows = []
        seen = set()
        for j, s in enumerate(content):
            m = TOKEN.match(s)
            if not m or j == 0:
                continue
            tok = int(m.group(1), 16)
            if tok < 0x05 or tok > 0x7F:
                continue  # tags occupy 0x05.. ; guard against stray values
            name = content[j - 1].strip()
            # Spec table cells like "Body — see note 1 following this table" carry
            # the real token name followed by an em-dash note. These are valid,
            # decodable tokens (used by older protocol versions); keep the name.
            name = re.split(r"\s*—\s*see note", name)[0].strip()
            if not re.fullmatch(r"[A-Za-z][A-Za-z0-9]*", name):
                continue
            if tok in seen:
                continue
            seen.add(tok)
            rows.append((tok, name))
        pages.append((page, PAGE_NAMES[page], rows))

    emit(pages)


def emit(pages):
    out = []
    out.append("// Code generated from [MS-ASWBXML] v20250520. DO NOT EDIT.")
    out.append("//")
    out.append("// Source: docs/Exchange_ActiveSync_Documentation/[MS-ASWBXML].pdf,")
    out.append("// text-extracted and parsed by tools/genwbxml/genwbxml.py. Each EAS")
    out.append("// WBXML code page and its tag tokens are reproduced verbatim from the")
    out.append("// spec's code-page tables. Regenerate rather than hand-editing.")
    out.append("")
    out.append("package wbxml")
    out.append("")
    out.append("// Tag identifies an EAS WBXML element: the high byte is the code page,")
    out.append("// the low byte is the tag token within that page.")
    out.append("type Tag uint16")
    out.append("")
    out.append("// Page returns the code page (namespace) the tag belongs to.")
    out.append("func (t Tag) Page() byte { return byte(t >> 8) }")
    out.append("")
    out.append("// Token returns the tag token within its code page.")
    out.append("func (t Tag) Token() byte { return byte(t) }")
    out.append("")
    out.append("// Name returns the spec tag name, or \"\" if unknown.")
    out.append("func (t Tag) Name() string { return tagNames[t] }")
    out.append("")

    # Constants grouped per page.
    out.append("const (")
    for page, name, rows in pages:
        if not rows:
            out.append(f"\t// Code page {page}: {name} (no tags in use).")
            out.append("")
            continue
        out.append(f"\t// Code page {page}: {name}.")
        for tok, tag in rows:
            ident = f"Tag{name}{tag}"
            val = (page << 8) | tok
            out.append(f"\t{ident} Tag = 0x{val:04X}")
        out.append("")
    out.append(")")
    out.append("")

    # codePageName lookup.
    out.append("// codePageName maps a code page number to its spec name (debug/trace).")
    out.append("var codePageName = map[byte]string{")
    for page, name, rows in pages:
        out.append(f"\t{page}: {gostr(name)},")
    out.append("}")
    out.append("")

    # tagNames lookup.
    out.append("// tagNames maps every known Tag to its spec tag name.")
    out.append("var tagNames = map[Tag]string{")
    for page, name, rows in pages:
        for tok, tag in rows:
            ident = f"Tag{name}{tag}"
            out.append(f"\t{ident}: {gostr(tag)},")
    out.append("}")
    out.append("")

    sys.stdout.write("\n".join(out))

    # Stats to stderr.
    total = sum(len(r) for _, _, r in pages)
    sys.stderr.write(f"pages={len(pages)} tags={total}\n")
    for page, name, rows in pages:
        sys.stderr.write(f"  page {page:2d} {name:18s} {len(rows)} tags\n")


def gostr(s):
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'


if __name__ == "__main__":
    main()
