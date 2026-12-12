---
description: "PicoClaw documentation is organized by document type first and language second."
---
# PicoClaw Documentation

PicoClaw documentation is organized by document type first and language second.

This file describes the recommended documentation layout, how translated files should be named, and what `make lint-docs` currently checks locally.

These conventions are intended as contributor guidance for new or moved docs. Existing docs may still have historical exceptions, and `make lint-docs` only checks a common subset of the patterns described here.

## Reader Navigation

If you are browsing docs rather than reorganizing them, start with these directory indexes:

- [Documentation Home](index.md): user-facing landing page with quick start and reading paths.
- [Guides](guides/): setup, configuration, provider, and workflow guides.
- [Reference](reference/): precise configuration and behavior reference.
- [Operations](operations/): troubleshooting, debugging, and backup/restore material.
- [Security](security/): security-focused guides and controls.
- [Architecture](architecture/): implementation notes and internal design docs.
- [Tools](tools/): tool-specific deep dives.
- [Design Notes](design/): proposals and investigations.
- [Migration](migration/): upgrade and migration notes.
- [Maintenance status](project/maintenance-status.md): upstream vs fork release dates and the migration path.

For channel-specific setup, start with [Chat Apps Configuration](guides/chat-apps.md) and then drill into `docs/channels/<name>/README.md` as needed.

## Principles

- Choose the document type directory first. Do not create language buckets such as `docs/zh/` or `docs/fr/`.
- Keep each translated document next to its English source document.
- Use English as the base filename with no locale suffix.
- Use lowercase locale suffixes for translations, for example `configuration.zh.md` or `README.zh.md`.
- Keep the documentation set in English and Chinese. README translations are limited to Chinese.
- Keep module-specific docs next to the code they describe instead of moving them into `docs/`.

## Recommended Directories

- `README.md`: English project entry document at the repository root.
- `docs/index.md`: user-facing documentation homepage, allowed alongside `docs/README.md`.
- `docs/project/`: translated project entry documents such as `README.zh.md` and `CONTRIBUTING.zh.md`.
- `docs/guides/`: setup and usage guides.
- `docs/reference/`: reference material and detailed configuration docs.
- `docs/operations/`: debugging and troubleshooting docs.
- `docs/security/`: security-related documentation.
- `docs/architecture/`: architecture and internal design notes.
- `docs/channels/`: channel-specific integration guides.
- `docs/design/`: design proposals and investigations.
- `docs/migration/`: migration notes.
- `docs/tools/`: tool-specific deep dives that go beyond configuration snippets.

## Recommended Naming

- English documents use the base filename:
  - `README.md`
  - `configuration.md`
- Translations use `.<locale>.md`:
  - `README.zh.md`
  - `configuration.zh.md`
  - `pkg/channels/README.zh.md`
- Code-adjacent translated READMEs follow the same rule:
  - `pkg/audio/asr/README.zh.md`
  - `pkg/isolation/README.zh.md`

## Common Patterns To Avoid

- Root-level translated entry docs such as `README.zh.md` or `CONTRIBUTING.zh.md`
  - Use `docs/project/README.zh.md` or `docs/project/CONTRIBUTING.zh.md` instead.
- Language directories under `docs/` such as `docs/zh/`, `docs/ZH/`, `docs/ja/`, or `docs/fr/`
  - Use `docs/<type>/<name>.<locale>.md` instead.
- Nested locale buckets such as `docs/guides/zh/configuration.md` or `docs/channels/telegram/zh/README.md`
  - Keep translations beside the English source file instead.
- Legacy translation filenames such as `README_zh.md` or `README_CN.md`
  - Use `README.zh.md`.
- Non-canonical locale suffixes such as `configuration_zh.md` or `configuration.ZH.md`
  - Use lowercase `.<locale>.md`, for example `configuration.zh.md`.

## Translation Placement

- For docs under `docs/guides`, `docs/reference`, `docs/operations`, `docs/security`, `docs/architecture`, `docs/channels`, `docs/migration`, and `docs/tools`, keep translations beside the English source file.
- For project entry translations, keep translated files in `docs/project/` and keep the English source in the repository root.
- In most cases, each translated file should have an English source document:
  - `docs/guides/configuration.zh.md` usually sits beside `docs/guides/configuration.md`
  - `docs/project/README.zh.md` usually corresponds to `README.md`
- Exception: `docs/design/` may contain locale-specific working notes without an English source document. The naming rules still apply there.

## Code-Adjacent Docs

Keep documentation next to the implementation when it primarily describes a package, command, example, or subproject.

Examples:

- `pkg/**/README.md`
- `cmd/**/README.md`
- `web/README.md`
- `examples/**/README.md`

These files still follow the same translation naming rules.

## Adding a New Document

1. Pick the correct document type directory.
2. Create the English source file first.
3. Add translated siblings after the English source exists when that source is part of the same docs set.
4. Update links from existing docs when the new doc becomes a navigation target.
5. Run `make lint-docs` locally when adding or moving docs.

## Documentation Site

The site at <https://afjcjsbx.github.io/picoclaw/> is built with Docusaurus from `website/` and reads this directory unchanged. Preview it with `cd website && npm install && npm start`; `.github/workflows/docs.yml` builds it on every docs change and deploys `main`.

- The sidebar is the explicit list in `website/sidebars.js`. A new page is published and searchable without it, but only appears in the sidebar once you add it there.
- Section indexes are `README.md` files and become the directory page. Directory links such as `../channels/telegram/` are rewritten to the index file at build time.
- A `.zh.md` file is published in the 简体中文 locale when its English source exists; untranslated pages fall back to English there. `website/scripts/sync-i18n.mjs` does the copy, so there is no pairing file to maintain.
- GitHub alerts (`> [!NOTE]`, `[!TIP]`, `[!WARNING]`) render as admonitions.
- Old Jekyll URLs (`/guides/providers.html`) redirect to the new ones (`/docs/guides/providers/`).
- Submit `https://afjcjsbx.github.io/picoclaw/sitemap.xml` directly in Google Search Console and Bing Webmaster Tools: crawlers only read `robots.txt` at the host root, not at the project path.

## Examples

- New setup guide:
  - `docs/guides/launcher-setup.md`
  - `docs/guides/launcher-setup.zh.md`
- New security guide:
  - `docs/security/token-rotation.md`
- New translated package README:
  - `pkg/channels/README.zh.md`

## Validation

Run:

```bash
make lint-docs
```

The local docs linter currently checks these common cases:

- no root-level translated `README` or `CONTRIBUTING` files
- no `docs/<locale>/` language buckets, regardless of case
- no nested locale buckets under typed docs directories
- no legacy `README_*.md` filenames
- no non-canonical translation-like filenames such as `_zh.md` or `.ZH.md`
- no extra Markdown files directly under `docs/` except `docs/README.md` and `docs/index.md`
- every translated Markdown file has a matching English source file
  - except for locale-specific working notes under `docs/design/`

`make lint-docs` is a local consistency check for common naming and placement mistakes. It helps contributors stay close to the recommended layout, but it is not intended to describe every acceptable documentation pattern in the repository.

When a check fails, `make lint-docs` prints the failing path, the reason, and a suggested fix.

If you change these recommendations or want the local linter to reflect them more closely, update this file and `scripts/lint-docs.sh` together.
