#!/usr/bin/env python3
"""Build the website into _site/: site/index.html plus the docs from README.md.

GitHub renders the Markdown (needs `gh`, logged in or with GH_TOKEN), so there
is nothing to install. Usage: site/build.py [README.md]
"""
import json
import re
import shutil
import subprocess
import sys
from html import unescape
from pathlib import Path

REPO = "chriha/tines"
SKIP = {"Development", "License"}  # README sections that are not for users
SITE = Path(__file__).resolve().parent
ROOT = SITE.parent
OUT = ROOT / "_site"


def slug(text):
    """GitHub's heading anchor, so links between README sections keep working."""
    return re.sub(r"[^\w\- ]", "", text.lower()).strip().replace(" ", "-")


def render(markdown):
    body = json.dumps({"text": markdown, "mode": "gfm", "context": REPO})
    return subprocess.run(["gh", "api", "-X", "POST", "markdown", "--input", "-"],
                          input=body, capture_output=True, text=True, check=True).stdout


def docs(html):
    """Return (toc, body) for every h2 section that is not in SKIP."""
    toc, body = [], []
    # Everything before the first h2 is the README intro; the page has its own.
    for section in re.split(r"(?=<h2\b)", html)[1:]:
        heads = [(lvl, re.sub(r"<[^>]+>", "", inner).strip())
                 for lvl, inner in re.findall(r"<h([23])\b[^>]*>(.*?)</h\1>", section, re.S)]
        if unescape(heads[0][1]) in SKIP:
            continue
        links = [f'<a href="#{slug(unescape(t))}">{t}</a>' for _, t in heads]
        sub = "".join(f"<li>{a}</li>" for a in links[1:])
        toc.append(f"<li>{links[0]}{f'<ul>{sub}</ul>' if sub else ''}</li>")
        ids = iter(slug(unescape(t)) for _, t in heads)
        section = re.sub(r"<h([23])\b[^>]*>", lambda m: f'<h{m[1]} id="{next(ids)}">', section)
        section = re.sub(r'href="(?![a-z]+:|#)', f'href="https://github.com/{REPO}/blob/main/', section)
        body.append(section)
    if not body:
        sys.exit("no h2 sections found in the README")
    return f"<ul>{''.join(toc)}</ul>", "".join(body)


def main():
    readme = Path(sys.argv[1]) if len(sys.argv) > 1 else ROOT / "README.md"
    toc, body = docs(render(readme.read_text()))
    page = (SITE / "index.html").read_text()
    for marker, html in (("<!-- toc -->", toc), ("<!-- docs -->", body)):
        if marker not in page:
            sys.exit(f"{marker} is missing in site/index.html")
        page = page.replace(marker, html)
    # A renamed README heading must not leave dead links on the page.
    dead = set(re.findall(r'href="#([^"]+)"', page)) - set(re.findall(r'\bid="([^"]+)"', page))
    if dead:
        sys.exit(f"links to missing sections: {', '.join(sorted(dead))}")
    shutil.copytree(SITE, OUT, dirs_exist_ok=True, ignore=shutil.ignore_patterns("*.py", "__pycache__"))
    (OUT / "index.html").write_text(page)
    print(f"built {OUT / 'index.html'}")


if __name__ == "__main__":
    main()
