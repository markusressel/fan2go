#!/usr/bin/env python3
"""
Checks the links of docs/javascripts/terms.js against a built site: each target page has to exist, and so does its
anchor. The strict build of Zensical can't see these links, because the script makes them in the browser.

    scripts/check-terms.py site/        # after `zensical build`; `make docs` runs both
"""

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def main() -> int:
    site = Path(sys.argv[1] if len(sys.argv) > 1 else ROOT / "site")
    script = (ROOT / "docs" / "javascripts" / "terms.js").read_text()
    block = re.search(r"// TERMS-BEGIN\s+const TERMS = (\{.*?\});\s+// TERMS-END", script, flags=re.S)
    if not block:
        print("terms.js: no TERMS block between // TERMS-BEGIN and // TERMS-END", file=sys.stderr)
        return 1
    terms = json.loads(block.group(1))
    broken = []
    for kind, entries in terms.items():
        for term, target in entries.items():
            path, _, anchor = target.partition("#")
            page = site / path / "index.html"
            if not page.is_file():
                broken.append(f"{kind} {term!r}: no page {path}")
            elif anchor and f'id="{anchor}"' not in page.read_text():
                broken.append(f"{kind} {term!r}: no anchor #{anchor} on {path}")
    for line in broken:
        print(line, file=sys.stderr)
    return 1 if broken else 0


if __name__ == "__main__":
    sys.exit(main())
