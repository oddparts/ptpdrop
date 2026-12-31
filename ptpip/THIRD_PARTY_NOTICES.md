# Third-party notices

This repository is distributed under the BSD 3-Clause License. The `ptpip` module contains no third-party code and has no third-party runtime dependencies.

## libpict

The constant generator reads numeric definitions from the pinned `src/ptp.h` of [libpict](https://github.com/petabyt/libpict), commit `c6a02bcff6e2283783695eb6e5cdf9e6201bcf3d`. That source is licensed under the Apache License 2.0. The complete license text is in `LICENSES/Apache-2.0.txt`. Only curated numeric assignments are used; libpict C code and comments are not incorporated.

## Reference-only sources

libgphoto2 (LGPL-2.0-or-later), Wireshark (GPL-2.0-or-later), and airnef (GPL-3.0) may be consulted as ephemeral, read-only cross-check references during development. They are not committed, linked, or redistributed in source or binary artifacts. Proprietary EDSDK, Nikon, and Sony SDK headers are excluded entirely.
