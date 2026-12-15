# Homepage Insider section

The homepage Insider section uses the News Hour poster’s chamfered frames,
opposing corner brackets, warm ink on charcoal, and orange accents. Montserrat
sets the headlines, Lora the reading copy, and system monospace the episode
details. The tiles stack on narrow screens. The original poster and its grid
are in the [News Hour checkpoint](../brand-assets/insider-styleguide/posters/checkpoints/news-hour-3x4-2026-12-09/).

The [full Insider site skin](../brand-assets/insider-skin/skin.css) and
[poster tile kit](../brand-assets/nvh-kit/kit.css) are standalone stylesheets.
The homepage applies the relevant rules within `.home-insider` so the other
homepage sections retain their own typography and layout.

The section uses the `insiderVisible` feature gate and links to
`https://insider.btcpp.dev/`. The Insider logo retains the masthead crop and
sits below the copy and episode preview. The font licenses are in `static/fonts/`.

## News Hour preview

- Account: https://x.com/btcinsider__
- Episode post: https://x.com/btcinsider__/status/2123839062238810148
- Full replay: https://x.com/i/broadcasts/2WXPjaJrnEyAYK
- Episode date: November 20, 2026.
- Guest/topic: @jungly; P2Pool v2 and testnet5.
- Source excerpt: 08:00–08:24 of the replay (after the opening countdown).
- Local video: `static/video/insider-news-hour-20261120.mp4`.
- Local poster: `static/img/home/insider-news-hour-20261120.jpg`.

This is a silent visual preview, not an audio excerpt. The adjacent full-episode
link opens the original recording with sound. It does not autoplay: the MP4
uses `preload="none"` and starts only after clicking Play preview. It pauses
when scrolled out of view or when the tab is hidden. Native controls remain
available if JavaScript is disabled. No X embed or tracking script is loaded.

The MP4 is H.264, 960×540, 24 fps, CRF 27 with faststart. The poster is a frame
16 seconds into the excerpt. Replace the clip, poster, date, caption and replay
link together when curating another episode; this is not an automatic feed.
