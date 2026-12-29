"""Unpack existing SIL OFL webfonts for MyGo. Requires fonttools 4.60.1 and brotli 1.1.0."""
from pathlib import Path
from fontTools.ttLib import TTFont

here = Path(__file__).resolve().parent
source = here.parents[1] / "web" / "fonts"
target = here / "fonts"
target.mkdir(exist_ok=True)
for name in ("fusion-sans-sc-regular", "fusion-sans-sc-semibold", "ibm-plex-sans-latin"):
    with TTFont(source / f"{name}.woff2", recalcTimestamp=False) as font:
        font.flavor = None
        font.save(target / f"{name}.ttf")
    with TTFont(target / f"{name}.ttf") as check:
        assert check.getBestCmap() == TTFont(source / f"{name}.woff2").getBestCmap()
for name in ("Fusion-Sans-SC-OFL.txt", "IBM-Plex-OFL.txt"):
    (target / name).write_bytes((source / name).read_bytes())
