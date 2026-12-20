#!/usr/bin/env python3
"""Merge an x64 and an arm64 macOS .app into one universal .app (runs on
Intel and Apple Silicon). Does what @electron/universal does, but works on
Linux: identical files are copied, differing Mach-O files are combined with
lipo (llvm-lipo works), anything else that differs is an error.
usage: mac-universal.py X64.app ARM64.app OUT.app"""
import filecmp, os, shutil, subprocess, sys

x64, arm, out = sys.argv[1:4]
MACHO = {b'\xcf\xfa\xed\xfe', b'\xfe\xed\xfa\xcf', b'\xca\xfe\xba\xbe', b'\xbe\xba\xfe\xca'}

def is_macho(p):
    with open(p, 'rb') as f:
        return f.read(4) in MACHO

if os.path.exists(out):
    shutil.rmtree(out)
shutil.copytree(arm, out, symlinks=True)
merged = 0
for root, dirs, files in os.walk(arm):
    for name in files:
        a = os.path.join(root, name)
        rel = os.path.relpath(a, arm)
        x = os.path.join(x64, rel)
        o = os.path.join(out, rel)
        if os.path.islink(a):
            continue
        if not os.path.exists(x):
            continue  # arm64-only file (e.g. v8_context_snapshot.arm64.bin): already copied
        if filecmp.cmp(a, x, shallow=False):
            continue
        if is_macho(a) and is_macho(x):
            subprocess.run(['lipo', '-create', '-output', o, x, a], check=True)
            shutil.copymode(a, o)
            merged += 1
        else:
            sys.exit(f'non-binary file differs between builds: {rel}')
# files only the x64 build has (e.g. v8_context_snapshot.x86_64.bin)
added = 0
for root, dirs, files in os.walk(x64):
    for name in files + [d for d in dirs if os.path.islink(os.path.join(root, d))]:
        xp = os.path.join(root, name)
        rel = os.path.relpath(xp, x64)
        o = os.path.join(out, rel)
        if not os.path.lexists(o):
            os.makedirs(os.path.dirname(o), exist_ok=True)
            if os.path.islink(xp):
                os.symlink(os.readlink(xp), o)
            else:
                shutil.copy2(xp, o)
            added += 1
print(f'universal app: {out} ({merged} binaries merged, {added} x64-only files added)')
