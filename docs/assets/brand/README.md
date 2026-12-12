# runtime-manager logo guide

## 1. The logo

**The orbit.** An open ring with a dot in its gap: an addon on the ring of its cluster, and the reconcile loop that keeps it there.

- One line weight, round ends. The ring is the only curve.
- Black or white only. No other colour.
- The wordmark is drawn with the same line, as square lowercase letters. It is not a font, so no font licence is needed.

| File | Use it for |
|---|---|
| `runtime-manager-horizontal.svg` | Default logo: README header, website header, slides |
| `runtime-manager-stacked.svg` | Square-ish spaces: posters, title slides, stickers |
| `runtime-manager-mark.svg` | The mark alone, 48 px and larger |
| `runtime-manager-mark-small.svg` | The mark at 16-47 px (thicker line, wider gap, 2 px line at 16 px) |
| `runtime-manager-wordmark.svg` | The name alone, when the mark is already on the page |
| `*-white.svg`, `runtime-manager-mark-reversed.svg` | White on dark backgrounds. The reversed mark is 1 unit thinner per side, because white on black looks heavier |
| `runtime-manager-mark-app-icon.svg` | White mark on a black rounded square |
| `runtime-manager-mark-square.svg`, `runtime-manager-mark-favicon.svg` | Avatar master, and a tight square for browser tabs |
| `web/` | `favicon.ico`, `favicon.svg`, PNG icons, `site.webmanifest`, `head-snippet.html` (made from the small cut) |
| `*-stroke.svg` | Editable source (stroked lines). Edit these, not the masters |

The masters are filled outlines, checked against the stroked source: 0 different pixels at 1024 px.

## 2. Construction

- Canvas 256 × 256. Line weight 24 (12 each side of the centre line).
- Ring: centre 128, 128, radius 80. The gap is 60°, from -75° to -15° (the upper right).
- Dot: radius 14, on the ring's centre line at -45°, in the middle of the gap.
- Small cut: line 32, radius 76, dot radius 18, gap 90° (from -90° to 0°), so the gap stays open at 16 px.
- Wordmark: x-height 128, same 24 line, square corners with round outer joins, 30 units between letters.
- Horizontal lockup: mark at 1×, so it has the same line weight as the letters. It is centred on the x-height, 56 units before the "r".
- Stacked lockup: mark at 1.6×, centred 48 units above the tallest letter.

## 3. Clear space

Keep empty space of at least **2 line weights** on every side (48 units at master size).
That is about the size of the gap in the ring.

## 4. Minimum size

| Version | Minimum |
|---|---|
| Mark | 48 px; below that use `runtime-manager-mark-small.svg`, down to 16 px |
| Horizontal lockup | 200 px wide (the name is long) |
| Stacked lockup | 140 px wide |

## 5. Colour

| | HEX | RGB |
|---|---|---|
| Black | `#000000` | 0 0 0 |
| White | `#FFFFFF` | 255 255 255 |

Black on light backgrounds, white on dark backgrounds. Nothing else.

## 6. Do not

- Add colour, gradients, shadows or outlines.
- Close the ring, move the dot out of the gap, or add a second dot.
- Give the mark and the wordmark different line weights in the horizontal lockup.
- Stretch, rotate or re-space the letters.
- Put the mark inside another circle or badge (a platform's own round avatar crop is fine).
- Set "runtime-manager" in a font next to the mark instead of using the drawn wordmark.

## 7. Rebuild

`build_runtime_manager.py` makes every master and stroke source from the coordinates above.
Change a value there and run `python3 build_runtime_manager.py <out-dir>`.
The `-black`, `-white`, `-square`, `-favicon`, `-app-icon`, PNG and `web/` files were exported from the masters. Export them again after a change.

A trademark search was not done. Do one before wide use.
