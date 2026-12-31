#!/usr/bin/env python3
"""生成 AgentFusion 随包字体（DESIGN_TOKENS §13、FRONTEND_ARCHITECTURE「字体」）。

只在上游字体或字符集改变时运行；常规 Go 构建直接 go:embed 本目录里已生成的 TTF，
成品不需要 Python。依赖只装在构建者自己的环境里，不进仓库：

    python3 -m pip install "fonttools>=4.60"
    python3 native/internal/components/fonts/subset_fonts.py \
        --noto  /path/to/NotoSansSC[wght].ttf \
        --inter /path/to/Inter-4.1/extras/ttf \
        --mono  /path/to/JetBrainsMono-2.304/fonts/ttf

上游（全部 SIL OFL 1.1，许可证随字体放在本目录）：
  - Noto Sans SC 可变字体（github.com/notofonts/noto-cjk，Sans/Variable/TTF）：
    子集到《通用规范汉字表》8105 字 ∪ GB 2312 全部字符 ∪ 中文标点、全角、注音、常用符号，
    wght 轴收窄到 400–600（常规/中粗/半粗三个命名实例，默认实例改成 400），
    族名改为 "Fusion Sans SC"（OFL 保留名 "Source" 不得用于修改版，所以换名）。
  - Inter 4.1 静态 Regular / Medium / SemiBold（github.com/rsms/inter releases）：
    子集到拉丁（含拼音声调字母）、希腊、西里尔、数字与标点、箭头与常用技术符号，
    保留全部 OpenType 特性（tnum、cv11、ss01、case……）。中文语境的弯引号、省略号、
    破折号不放进 Inter，让它们落到 Fusion Sans SC 的全角字形（见 CJK_PUNCT）。
  - JetBrains Mono NL 2.304 静态 Regular / Bold（NL = 无连字版）：子集到拉丁、希腊、西里尔、
    制表符与箭头。代理输出的代码要逐字可读，<= != -> 不能被连字成 ≤ ≠ →。
"""
from __future__ import annotations

import argparse
from pathlib import Path

from fontTools import subset
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer

HERE = Path(__file__).resolve().parent

CJK_FAMILY = "Fusion Sans SC"
CJK_PS = "FusionSansSC"

# 中文语境下应当用全角字形的标点：‘ ’ “ ” — …。Inter 里不收，交给中文字体。
# 间隔号 · (U+00B7) 保留在 Inter：界面元信息用 " · " 做分隔，全角会太宽。
CJK_PUNCT = {0x2018, 0x2019, 0x201C, 0x201D, 0x2014, 0x2026}


def rng(a: int, b: int) -> set[int]:
    return set(range(a, b + 1))


def gb2312() -> set[int]:
    out = set()
    for hi in range(0xA1, 0xF8):
        for lo in range(0xA1, 0xFF):
            try:
                out.add(ord(bytes([hi, lo]).decode("gb2312")))
            except UnicodeDecodeError:
                pass
    return out


def tongyong() -> set[int]:
    text = (HERE / "charset-tongyong-8105.txt").read_text(encoding="utf-8")
    chars = [c for c in text.split() if c]
    assert len(chars) == 8105, len(chars)
    return {ord(c) for c in chars}


def cjk_unicodes() -> set[int]:
    u = tongyong() | gb2312()
    for a, b in [
        (0x0020, 0x007E),  # ASCII：回退时字距不乱
        (0x00A0, 0x00FF),
        (0x2010, 0x2027), (0x2030, 0x203B),  # 中文常用标点（含 —— ……）
        (0x2100, 0x218F),  # ℃ № Ⅰ Ⅱ
        (0x2190, 0x21FF), (0x2200, 0x22FF),
        (0x2460, 0x24FF),  # ① ② ⑴
        (0x2500, 0x257F), (0x25A0, 0x25FF), (0x2600, 0x266F),
        (0x3000, 0x303F),  # CJK 标点：、。〈〉《》「」『』【】〔〕
        (0x3040, 0x30FF),  # 假名（日文引用时不至于掉到雅黑）
        (0x3100, 0x312F), (0x31A0, 0x31BF),  # 注音
        (0x3200, 0x32FF),  # ㈠ ㊣
        (0xFE10, 0xFE1F), (0xFE30, 0xFE4F),  # 竖排/兼容标点
        (0xFF00, 0xFFEF),  # 全角 ASCII 与半角片假名
    ]:
        u |= rng(a, b)
    return u


def latin_unicodes() -> set[int]:
    u = set()
    for a, b in [
        (0x0020, 0x007E), (0x00A0, 0x024F),  # Latin-1、扩展 A/B（拼音 ǎ ǐ ǒ ǔ ǖ ǘ ǚ ǜ）
        (0x0250, 0x02FF),  # IPA 与修饰字母
        (0x0300, 0x036F),  # 组合附加符
        (0x0370, 0x03FF), (0x0400, 0x045F),  # 希腊、西里尔基本
        (0x1E00, 0x1EFF),  # 扩展附加（越南语等）
        (0x2000, 0x206F),  # 一般标点（减去 CJK_PUNCT）
        (0x2070, 0x209F), (0x20A0, 0x20BF),  # 上下标、货币
        (0x2100, 0x214F), (0x2150, 0x218F),
        (0x2190, 0x21FF), (0x2200, 0x22FF),
        (0x2300, 0x23FF),  # ⌘ ⌥ ⌫ ⏎
        (0x25A0, 0x25FF), (0x2713, 0x2717),
    ]:
        u |= rng(a, b)
    return u - CJK_PUNCT


def mono_unicodes() -> set[int]:
    u = set()
    for a, b in [
        (0x0020, 0x007E), (0x00A0, 0x024F), (0x0370, 0x03FF), (0x0400, 0x045F),
        (0x2000, 0x206F), (0x20A0, 0x20BF), (0x2100, 0x214F), (0x2190, 0x21FF),
        (0x2200, 0x22FF), (0x2300, 0x23FF), (0x2500, 0x259F), (0x25A0, 0x25FF),
        (0xE0A0, 0xE0B3),  # Powerline
    ]:
        u |= rng(a, b)
    return u


def options() -> subset.Options:
    opt = subset.Options()
    opt.layout_features = ["*"]
    opt.name_IDs = ["*"]
    opt.name_languages = ["*"]
    opt.notdef_outline = True
    opt.glyph_names = False
    opt.drop_tables += ["DSIG"]
    return opt


def do_subset(font: TTFont, unicodes: set[int], hinting: bool) -> None:
    font.recalcTimestamp = False  # 同样的输入生成同样的字节，避免无意义的二进制改动
    opt = options()
    opt.hinting = hinting
    s = subset.Subsetter(opt)
    s.populate(unicodes=unicodes)
    s.subset(font)


def rename_cjk(font: TTFont) -> None:
    name = font["name"]
    for rec in name.names:
        try:
            text = rec.toUnicode()
        except UnicodeDecodeError:
            continue
        text = text.replace("Noto Sans SC", CJK_FAMILY).replace("NotoSansSC", CJK_PS)
        text = text.replace("Noto Sans CJK SC", CJK_FAMILY).replace("NotoSansCJKsc", CJK_PS)
        rec.string = text
    fixed = {
        1: CJK_FAMILY, 2: "Regular", 4: f"{CJK_FAMILY} Regular", 6: f"{CJK_PS}-Regular",
        16: CJK_FAMILY, 17: "Regular", 25: CJK_PS,
        3: f"{CJK_PS}-Regular;subset of Noto Sans SC 2.004 for AgentFusion",
    }
    for nid, text in fixed.items():
        name.setName(text, nid, 3, 1, 0x409)
        if name.getName(nid, 1, 0, 0) is not None:
            name.setName(text, nid, 1, 0, 0)


def build_cjk(src: Path) -> None:
    font = TTFont(src)
    do_subset(font, cjk_unicodes(), hinting=False)
    font = instancer.instantiateVariableFont(font, {"wght": (400, 600)}, updateFontNames=False)
    font["OS/2"].usWeightClass = 400
    rename_cjk(font)
    for t in ("vhea", "vmtx", "VORG"):  # 界面不排竖排
        if t in font:
            del font[t]
    font.save(HERE / "FusionSansSC-VF.ttf")


def build_inter(src: Path) -> None:
    for w in ("Regular", "Medium", "SemiBold"):
        font = TTFont(src / f"Inter-{w}.ttf")
        do_subset(font, latin_unicodes(), hinting=True)
        font.save(HERE / f"Inter-{w}.ttf")


def build_mono(src: Path) -> None:
    for w in ("Regular", "Bold"):
        font = TTFont(src / f"JetBrainsMonoNL-{w}.ttf")
        do_subset(font, mono_unicodes(), hinting=True)
        font.save(HERE / f"JetBrainsMonoNL-{w}.ttf")


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--noto", type=Path, required=True, help="Noto Sans SC 可变字体 TTF")
    ap.add_argument("--inter", type=Path, required=True, help="Inter 发布包 extras/ttf 目录")
    ap.add_argument("--mono", type=Path, required=True, help="JetBrains Mono 发布包 fonts/ttf 目录")
    a = ap.parse_args()
    build_cjk(a.noto)
    build_inter(a.inter)
    build_mono(a.mono)
    for p in sorted(HERE.glob("*.ttf")):
        f = TTFont(p, lazy=True)
        print(f"{p.name:28s} {p.stat().st_size:>9,d} B  {len(f.getBestCmap()):>6d} 字符  {f['name'].getDebugName(1)}")


if __name__ == "__main__":
    main()
