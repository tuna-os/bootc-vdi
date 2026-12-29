#!/usr/bin/env bash
# Gets what run.py needs into a folder: a kernel with its modules, one module that
# Ubuntu leaves out, busybox, and the programs. Installs nothing.
# Usage: prepare.sh FOLDER CORRAL    (Ubuntu 24.04, with go, gcc, make, kmod, zstd, libnss3-tools)
set -euo pipefail
work=$1 corral=$(realpath "$2")
here=$(cd "$(dirname "$0")" && pwd)
version=${KERNEL:-6.8.0-163}
v=$version-generic
mkdir -p "$work/debs" "$work/bin" && cd "$work"
if [ ! -e tree/.done ]; then
  (cd debs && apt-get download -qq "linux-image-unsigned-$v" "linux-modules-$v" "linux-modules-extra-$v" \
    "linux-headers-$version" "linux-headers-$v" 2>/dev/null)
  for deb in debs/*.deb; do dpkg-deb --fsys-tarfile "$deb" | tar -x --keep-directory-symlink -C "$(mkdir -p tree && echo tree)" ; done
  touch tree/.done
fi
# dummy_hcd is a USB controller in software: what a gadget of Linux plays, the same
# Linux sees as plugged in.
if [ ! -e dummy/dummy_hcd.ko ]; then
  mkdir -p dummy
  curl -fsS -o dummy/dummy_hcd.c "https://raw.githubusercontent.com/torvalds/linux/v${version%%.0-*}/drivers/usb/gadget/udc/dummy_hcd.c"
  echo 'obj-m := dummy_hcd.o' >dummy/Makefile
  make -s -C "tree/usr/src/linux-headers-$v" M="$PWD/dummy" modules
fi
cp dummy/dummy_hcd.ko "tree/lib/modules/$v/kernel/drivers/usb/gadget/udc/"
depmod -b tree "$v"
cp "$corral" bin/corral
(cd "$here/.." && CGO_ENABLED=0 go build -o "$work/bin/corral-desk-usb" . && CGO_ENABLED=0 go build -o "$work/bin/" ./test/probe ./test/microphone)
# A smart card that QEMU makes needs certificates.
if [ ! -d cards ]; then
  mkdir cards && certutil -N -d sql:cards --empty-password
  head -c 64 /dev/urandom >cards/noise
  for i in 1 2 3; do certutil -S -d sql:cards -z cards/noise -s "CN=badge $i" -n "badge$i" -x -t TC,TC,TC >/dev/null 2>&1; done
fi
echo "$v" >version
