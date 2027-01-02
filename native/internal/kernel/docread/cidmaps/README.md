# Adobe CID → Unicode maps

`Adobe-<Ordering>-UCS2` from Adobe's cmap-resources (BSD-3-Clause, copyright
notice kept inside each file), gzip-compressed. Used when a Type0 font has no
ToUnicode CMap but declares an Adobe character collection (e.g. XeTeX with
FandolHei: `CIDSystemInfo << /Registry (Adobe) /Ordering (GB1) >>`), so its
codes are Adobe-GB1 CIDs.
