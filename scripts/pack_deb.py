#!/usr/bin/env python3
"""Pack a staging directory into a .deb without dpkg-deb (pure stdlib).

Unlike the build-guide template (which packs staging/DEBIAN + staging/add),
this tool packs the SAME layout dpkg-deb does: DEBIAN/ becomes the control
tarball, everything else under staging/ becomes the data tarball. Using one
layout for both packers removes the empty-fallback-package failure mode.

Usage: pack_deb.py --staging <dir> --output <file.deb>
Exit code 0 = pass.
"""
import argparse
import gzip
import io
import lzma
import os
import tarfile
import time

MAINT_SCRIPTS = {"preinst", "postinst", "prerm", "postrm", "config"}
DIR_MODE = 0o755
FILE_MODE = 0o644
EXEC_MODE = 0o755


def _mtime() -> int:
    return int(time.time())


def _arc(prefix: str, name: str | None = None) -> str:
    """Join an archive prefix and a name into a normalized ./a/b path.

    dpkg requires exact root-relative names ("./control", "./usr/..."),
    so "././x" or "./" + "." double dots are not acceptable.
    """
    parts = [p for p in (prefix, name) if p and p != "."]
    return "./" + "/".join(parts).replace(os.sep, "/") if parts else "./"


def _add_tree(tf: tarfile.TarFile, root: str, arc_prefix: str) -> int:
    n = 0
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        rel = os.path.relpath(dirpath, root)
        arc_dir = arc_prefix if rel == "." else os.path.join(arc_prefix, rel)
        if arc_dir != ".":
            info = tarfile.TarInfo(_arc(arc_dir))
            info.type = tarfile.DIRTYPE
            info.mode = DIR_MODE
            info.mtime = _mtime()
            info.uid = info.gid = 0
            info.uname = info.gname = "root"
            tf.addfile(info)
        for name in sorted(filenames):
            path = os.path.join(dirpath, name)
            arc_name = _arc(arc_dir, name)
            mode = EXEC_MODE if os.access(path, os.X_OK) else FILE_MODE
            if os.path.basename(path) in MAINT_SCRIPTS:
                mode = EXEC_MODE
            fi = tarfile.TarInfo(arc_name)
            fi.size = os.path.getsize(path)
            fi.mode = mode
            fi.mtime = _mtime()
            fi.uid = fi.gid = 0
            fi.uname = fi.gname = "root"
            with open(path, "rb") as f:
                tf.addfile(fi, f)
            n += 1
    return n


def _ar_header(name: str, size: int) -> bytes:
    # ar global header layout: name(16) mtime(12) uid(6) gid(6) mode(8)
    # size(10) magic(`\n)(2) = exactly 60 bytes
    return (f"{name:<16}{_mtime():>12}{0:>6}{0:>6}{0o644:>8}{size:<10}".encode()
            + b"\x60\n")


def _gzip_bytes(data: bytes) -> bytes:
    out = io.BytesIO()
    with gzip.GzipFile(fileobj=out, mode="wb", mtime=0) as g:
        g.write(data)
    return out.getvalue()


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--staging", required=True,
                    help="staging dir: DEBIAN/ + the full filesystem tree")
    ap.add_argument("--output", required=True, help="output .deb path")
    args = ap.parse_args()
    t0 = time.time()

    debian_dir = os.path.join(args.staging, "DEBIAN")
    if not os.path.isdir(debian_dir):
        raise SystemExit(f"ERROR: {debian_dir} not found in staging directory")

    # ---- data member: everything except DEBIAN/ ----
    data_buf = io.BytesIO()
    with tarfile.open(fileobj=data_buf, mode="w", format=tarfile.GNU_FORMAT) as tf:
        root_info = tarfile.TarInfo("./")
        root_info.type = tarfile.DIRTYPE
        root_info.mode = DIR_MODE
        root_info.mtime = _mtime()
        root_info.uid = root_info.gid = 0
        root_info.uname = root_info.gname = "root"
        tf.addfile(root_info)
        for entry in sorted(os.listdir(args.staging)):
            if entry == "DEBIAN":
                continue
            path = os.path.join(args.staging, entry)
            if not os.path.isdir(path):
                raise SystemExit(f"ERROR: unexpected loose file in staging root: {entry}")
            _add_tree(tf, path, entry)
    filters = [{"id": lzma.FILTER_LZMA2, "preset": 6}]
    data_xz = lzma.compress(data_buf.getvalue(), format=lzma.FORMAT_XZ, filters=filters)

    # ---- control member: dpkg expects control files at the tar ROOT ----
    control_buf = io.BytesIO()
    with tarfile.open(fileobj=control_buf, mode="w", format=tarfile.GNU_FORMAT) as tf:
        root_info = tarfile.TarInfo("./")
        root_info.type = tarfile.DIRTYPE
        root_info.mode = DIR_MODE
        root_info.mtime = _mtime()
        root_info.uid = root_info.gid = 0
        root_info.uname = root_info.gname = "root"
        tf.addfile(root_info)
        _add_tree(tf, debian_dir, ".")
    control_gz = _gzip_bytes(control_buf.getvalue())

    members = [
        ("debian-binary", b"2.0\n"),
        ("control.tar.gz", control_gz),
        ("data.tar.xz", data_xz),
    ]
    with open(args.output, "wb") as out:
        out.write(b"!<arch>\n")
        for name, payload in members:
            out.write(_ar_header(name, len(payload)))
            out.write(payload)
            if len(payload) % 2:
                out.write(b"\n")

    size = os.path.getsize(args.output)
    print(f"built {args.output} ({size/1024/1024:.1f} MB) in {time.time()-t0:.1f}s")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
