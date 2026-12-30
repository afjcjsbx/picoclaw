import React from 'react';
import Layout from '@theme/Layout';
import Link from '@docusaurus/Link';
import CodeBlock from '@theme/CodeBlock';

const INSTALL = `curl -fsSL https://raw.githubusercontent.com/afjcjsbx/picoclaw/main/scripts/install.sh | sh`;
const INSTALL_WIN = `irm https://raw.githubusercontent.com/afjcjsbx/picoclaw/main/scripts/install.ps1 | iex`;

const STATS = [
  ['10–20 MB', 'RAM at idle'],
  ['< 1 s', 'Boot time'],
  ['1 binary', 'No runtime dependencies'],
  ['5 ISAs', 'RISC-V · ARM · MIPS · LoongArch · x86'],
];

const STEPS = [
  [
    '01',
    'Install',
    'Use the install script, grab a release binary, or build from source.',
    '/docs/guides/docker',
    'Install & Quick Start',
  ],
  [
    '02',
    'Add a model provider',
    'Configure model_list, fallbacks, and per-model parameters.',
    '/docs/guides/providers',
    'Providers & Models',
  ],
  [
    '03',
    'Connect a chat app',
    'Telegram, Discord, Slack, Matrix, WeCom, and more.',
    '/docs/guides/chat-apps',
    'Chat Apps',
  ],
];

const CARDS = [
  ['Quick Start', 'Install and run with the launcher or Docker.', '/docs/guides/docker'],
  ['Web UI', 'Configure and chat from the browser.', '/docs/guides/webui'],
  ['Providers', 'model_list, fallbacks, per-model parameters.', '/docs/guides/providers'],
  ['Chat Apps', 'Telegram, Discord, Slack, Matrix, WeCom and more.', '/docs/guides/chat-apps'],
  ['Configuration', 'Workspace layout, env vars, sandbox settings.', '/docs/guides/configuration'],
  ['Tools', 'Filesystem, exec, web, browser, cron, subagents.', '/docs/tools'],
  ['Plugins & Skills', 'Package skills and MCP servers as plugins.', '/docs/guides/plugins'],
  ['MCP', 'Connect any Model Context Protocol server.', '/docs/tools/mcp'],
  ['Memory & Sessions', 'Session scopes, Seahorse memory, pruning.', '/docs/guides/session-guide'],
  ['Security', 'Isolation, credential encryption, data filtering.', '/docs/security'],
  ['CLI Reference', 'Every picoclaw command and flag.', '/docs/reference/cli'],
  ['Architecture', 'Agent loop, routing, hooks, runtime events.', '/docs/architecture'],
];

// Original pixel-claw mark, coloured with a warm yellow → orange → red ramp.
const CLAW_COLORS = {
  Y: '#ffaf01',
  T: '#ff8204',
  O: '#ff5229',
  R: '#e51300',
  C: '#c4001d',
};

const CLAW_ROWS = [
  'YY.........YY',
  'YYYY.....YYYY',
  'TTTTT...TTTTT',
  '.OOOOO.OOOOO.',
  '..RRRRRRRRR..',
  '...RRRRRRR...',
  '....CCCCC....',
  '.....CCC.....',
  '......C......',
];

function PixelClaw({className}) {
  return (
    <svg
      className={className}
      viewBox="0 0 13 9"
      role="img"
      aria-label="PicoClaw pixel mark"
      shapeRendering="crispEdges">
      {CLAW_ROWS.map((row, y) =>
        row.split('').map((ch, x) =>
          ch === '.' ? null : (
            <rect key={`${x}-${y}`} x={x} y={y} width="1" height="1" fill={CLAW_COLORS[ch]} />
          ),
        ),
      )}
    </svg>
  );
}

function PixelArrow({className}) {
  return (
    <svg
      className={className}
      viewBox="0 0 7 5"
      aria-hidden="true"
      shapeRendering="crispEdges"
      fill="currentColor">
      <rect x="0" y="2" width="5" height="1" />
      <rect x="4" y="0" width="1" height="1" />
      <rect x="5" y="1" width="1" height="1" />
      <rect x="6" y="2" width="1" height="1" />
      <rect x="5" y="3" width="1" height="1" />
      <rect x="4" y="4" width="1" height="1" />
    </svg>
  );
}

function ArrowButton({to, href, primary, children}) {
  const className = `pc-btn ${primary ? 'pc-btn--primary' : 'pc-btn--ghost'}`;
  const inner = (
    <>
      <span>{children}</span>
      <PixelArrow className="pc-btn__arrow" />
    </>
  );
  if (href) {
    return (
      <a className={className} href={href} target="_blank" rel="noopener noreferrer">
        {inner}
      </a>
    );
  }
  return (
    <Link className={className} to={to}>
      {inner}
    </Link>
  );
}

export default function Home() {
  return (
    <Layout
      title="Documentation"
      description="PicoClaw is an ultra-lightweight personal AI assistant in Go for RISC-V, ARM and other single-board computers. Setup, providers, chat apps, tools, MCP, plugins and architecture.">
      <div className="pc-home">
        <header className="pc-hero">
          <div className="pc-frame pc-hero__frame">
            <div className="pc-eyebrow">
              <span className="pc-eyebrow__dot" aria-hidden="true" />
              PicoClaw Docs · Open source · Written in Go
            </div>
            <h1 className="pc-hero__title">
              The featherweight <PixelClaw className="pc-pixel-inline" />
              <br />
              AI agent that fits anywhere.
            </h1>
            <p className="pc-hero__lead">
              PicoClaw is an ultra-lightweight personal AI assistant written in Go. It runs on $10
              hardware with 10–20 MB RAM, boots in under a second, and ships as a single binary
              across RISC-V, ARM, MIPS, LoongArch, and x86.
            </p>
            <div className="pc-actions">
              <ArrowButton to="/docs/guides/docker" primary>
                Get started
              </ArrowButton>
              <ArrowButton to="/docs/guides/providers">Add a provider</ArrowButton>
              <ArrowButton to="/docs/guides/chat-apps">Connect a chat app</ArrowButton>
              <ArrowButton href="https://github.com/afjcjsbx/picoclaw">GitHub</ArrowButton>
            </div>
            <div className="pc-install">
              <div className="pc-install__item">
                <div className="pc-install__label">01 / Linux &amp; macOS</div>
                <CodeBlock language="bash">{INSTALL}</CodeBlock>
              </div>
              <div className="pc-install__item">
                <div className="pc-install__label">02 / Windows</div>
                <CodeBlock language="powershell">{INSTALL_WIN}</CodeBlock>
              </div>
            </div>
          </div>
        </header>

        <section className="pc-stats" aria-label="PicoClaw at a glance">
          <div className="pc-frame pc-stats__grid">
            {STATS.map(([big, small]) => (
              <div key={big} className="pc-stat">
                <strong>{big}</strong>
                <span>{small}</span>
              </div>
            ))}
          </div>
        </section>

        <section className="pc-section">
          <div className="pc-frame">
            <div className="pc-section__head">
              <div>
                <div className="pc-kicker">01 / Start here</div>
                <h2 className="pc-section__title">From zero to a running agent.</h2>
              </div>
              <p className="pc-section__note">Three steps, one binary, no runtime dependencies.</p>
            </div>
            <div className="pc-steps">
              {STEPS.map(([num, title, text, to, linkLabel]) => (
                <Link key={num} to={to} className="pc-step">
                  <span className="pc-step__num">{num}</span>
                  <span className="pc-step__title">{title}</span>
                  <span className="pc-step__text">{text}</span>
                  <span className="pc-step__link">
                    {linkLabel}
                    <PixelArrow className="pc-step__arrow" />
                  </span>
                </Link>
              ))}
            </div>
          </div>
        </section>

        <section className="pc-section pc-section--surface">
          <div className="pc-frame">
            <div className="pc-section__head">
              <div>
                <div className="pc-kicker">02 / Documentation</div>
                <h2 className="pc-section__title">Where to next?</h2>
              </div>
              <p className="pc-section__note">
                Guides, references, and internals for every part of PicoClaw.
              </p>
            </div>
            <div className="pc-cards">
              {CARDS.map(([title, text, to], i) => (
                <Link key={title} to={to} className="pc-card">
                  <span className="pc-card__top">
                    <span className="pc-card__num">{String(i + 1).padStart(2, '0')}</span>
                    <PixelArrow className="pc-card__arrow" />
                  </span>
                  <span className="pc-card__title">{title}</span>
                  <span className="pc-card__text">{text}</span>
                </Link>
              ))}
            </div>
          </div>
        </section>

        <section className="pc-section pc-quick">
          <div className="pc-frame pc-quick__inner">
            <div>
              <div className="pc-kicker">03 / Quick links</div>
              <h2 className="pc-section__title">Looking for something specific?</h2>
              <p className="pc-section__note pc-section__note--left">
                Press <kbd>Ctrl</kbd>/<kbd>⌘</kbd> + <kbd>K</kbd> to search the docs, or jump
                straight to the most-read pages.
              </p>
            </div>
            <div className="pc-quick__links">
              <Link to="/docs/guides/faq" className="pc-quick__link">
                FAQ
                <PixelArrow className="pc-quick__arrow" />
              </Link>
              <Link to="/docs/operations/troubleshooting" className="pc-quick__link">
                Troubleshooting
                <PixelArrow className="pc-quick__arrow" />
              </Link>
              <Link to="/docs/guides/webui" className="pc-quick__link">
                Web UI &amp; Launcher
                <PixelArrow className="pc-quick__arrow" />
              </Link>
              <Link to="/docs/reference/cli" className="pc-quick__link">
                CLI Reference
                <PixelArrow className="pc-quick__arrow" />
              </Link>
            </div>
          </div>
        </section>
      </div>
    </Layout>
  );
}
