# News Hour poster, 3:4 tile grid — checkpoint 2026-12-09

Matthew approved this design on 2026-12-09 ("Love love love it"). The folder is self-contained: open `poster.html` or run `./render.sh <name>` to rebuild the PNGs.

| File | What |
|---|---|
| `poster.html` | The poster. Every value lives here (layout, type, HUD linework). |
| `insider.css`, `fonts/` | The Insider styleguide tokens and bundled fonts. |
| `btcpp-insider-white.png` | Insider lockup. |
| `adam-back.jpg`, `adam-back-cutout.png` | Source photo and its cutout. |
| `tools/cutout.swift` | Background removal with macOS Vision. |
| `render.sh` | Headless Chrome export: `name.png` (1200×1600) and `name@2x.png` (2400×3200). |
| `quantum-news-hour-2026-12-11*.png` | The approved export. |

## The design

**Style:** Neo-Vectorheart. Monochrome HUD linework on near-black, with 45° chamfers and orange as the only accent. References: [CARI](https://cari.institute/aesthetics/neo-vectorheart), the [Neo-Vectorheart Are.na board](https://www.are.na/consumer-aesthetics-research-institute/neo-vectorheart-bsqzvucguf4), Evan Collins’s [Vectorheart Are.na board](https://www.are.na/evan-collins-1522646491/vectorheart-eqxlv27j7xo), and the [fandom gallery](https://aesthetics.fandom.com/wiki/Neo-Vectorheart) (Terminal, Kagami Smile, Valorant): thin white lines, brackets and readouts. It is not hearts and not colourful tiles. CARI’s own description is a half-revival of Vectorheart with punchy color. This poster keeps the 45° linework and uses orange as the only accent. [gmunk.com](https://gmunk.com) is a separate reference for futuristic UI, not a source for this poster.

**Grid:** the poster is the grid. It is 3 tiles wide and 4 tiles tall, each tile 384×385, with 12px padding and 12px gaps on a 1200×1600 canvas. Every element takes whole tiles.

| Row | Cols 1–2 | Col 3 |
|---|---|---|
| 1 | Title tile, 3 wide: `QUANTUM NEWS HOUR` (Montserrat 800, 52px, caps), then the topic huge (248px) | (title continues) |
| 2 | Guest photo, 2×2 | Date: `THIS FRIDAY` / `Fri` `Dec 11` (104px) |
| 3 | (photo continues) | Time: `STARTS` / `1 PM` (128px) / `EST` (76px, orange, letter-spacing 0) / barcode / `19H CENTRAL EUROPEAN TIME` (mono 14px) |
| 4 | Guest block, 2 wide: `SPECIAL GUEST` / name (Montserrat 112px) / role (Times 50px) | Insider lockup, with `X / @BTCINSIDER__` below it fitted to the lockup box width (308px) |

**Colour:**
- Background and tiles: `#111111`, never pure black.
- Ink: `#f4f0e7`. Dim linework: `#5a5852`.
- Orange: `#ff6719`. Use it only for the mono kickers, the slash marks, the top bar, `EST` and the arc around the guest's head.
- Every tile is black, including the title tile. A cream title tile was tried and dropped.

**Tile furniture, drawn by script into `#hud`:**
- A 1.5px ink frame with 30px 45° cuts at the top-right and bottom-left corners.
- 3px corner brackets at the top-left and bottom-right.
- A `NN / NAME` mono label at the bottom-right: SERIES, DATE, TIME, GUEST.IMG, GUEST, INSIDER.
- Tick rulers, barcodes, `+` crosshairs and orange `/////` slashes.

**Guest photo:**
- Cut out with `tools/cutout.swift`, then shown greyscale with `contrast(1.18)`.
- Width 132% of the tile, anchored to the bottom and centred.
- A target ring (r 288) with a 90° orange arc and cross lines sits *behind* the guest, in `#hud-back` inside the tile. Centre it on the head, with equal space each side, and put its top just above the hair.

## Next episode

1. Copy this folder, then swap the photo: `swiftc -O tools/cutout.swift -o /tmp/cutout && /tmp/cutout photo.jpg guest-cutout.png`.
2. Edit the text in `poster.html`: topic, date, time, European time, guest name, role, and the `SUBJECT / …` readout in the script.
3. Re-centre the ring on the new head with `hx` (`t.W * 0.528`), `hy` (`t.Y + 314`) and `R` (`288`) in the script, and re-check the photo `width` and `translateX`.
4. Run `./render.sh <name>`.

## TBD

Use the [tile kit](../../../../nvh-kit/kit.css) to turn this checkpoint’s grid and frame drawing into a reusable template for future episodes.
