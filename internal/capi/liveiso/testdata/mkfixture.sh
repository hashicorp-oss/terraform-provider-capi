#!/bin/sh
# Copyright IBM Corp. 2021, 2026
# SPDX-License-Identifier: MPL-2.0
#
# Rebuilds coreos-fixture.iso.gz: a tiny ISO 9660 image laid out like a
# Fedora CoreOS live ISO (coreos/igninfo.json naming a 64 KiB Ignition embed
# area, coreos/kargs.json naming two 256-byte karg areas inside
# EFI/fedora/grub.cfg and isolinux/isolinux.cfg), built the way the
# distribution builds its own: genisoimage-compatible options, Rock Ridge and
# Joliet over an 8.3 primary tree. The tests read the gzipped image and never
# need xorriso; run this only to change the fixture:
#
#   sh internal/capi/liveiso/testdata/mkfixture.sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

root="$work/root"
mkdir -p "$root/coreos" "$root/images/pxeboot" "$root/EFI/fedora" "$root/isolinux"

default='rw coreos.liveiso=fixture ignition.firstboot ignition.platform.id=metal'
size=256

# One karg area: the default arguments, a newline, then '#' up to size.
area() {
	printf '%s\n' "$default"
	n=$((size - ${#default} - 1))
	i=0
	while [ "$i" -lt "$n" ]; do
		printf '#'
		i=$((i + 1))
	done
}

grub_head="menuentry 'Fixture CoreOS (Live)' --class fedora {
	linux /images/pxeboot/vmlinuz "
{
	printf '%s' "$grub_head"
	area
	printf '\n\tinitrd /images/pxeboot/initrd.img /images/ignition.img\n}\n'
} >"$root/EFI/fedora/grub.cfg"

isolinux_head="label linux
  menu label ^Fixture CoreOS (Live)
  kernel /images/pxeboot/vmlinuz
  append initrd=/images/pxeboot/initrd.img,/images/ignition.img "
{
	printf '%s' "$isolinux_head"
	area
	printf '\n'
} >"$root/isolinux/isolinux.cfg"

grub_off=${#grub_head}
isolinux_off=${#isolinux_head}

printf '{\n  "file": "images/ignition.img"\n}\n' >"$root/coreos/igninfo.json"
cat >"$root/coreos/kargs.json" <<EOF
{
  "default": "$default",
  "files": [
    {
      "end": "\n",
      "offset": $grub_off,
      "pad": "#",
      "path": "EFI/fedora/grub.cfg"
    },
    {
      "end": "\n",
      "offset": $isolinux_off,
      "pad": "#",
      "path": "isolinux/isolinux.cfg"
    }
  ],
  "size": $size
}
EOF

# The embed area: zeros, as the distribution ships it.
dd if=/dev/zero of="$root/images/ignition.img" bs=1024 count=64 2>/dev/null
printf 'not a kernel\n' >"$root/images/pxeboot/vmlinuz"
printf 'not an initrd\n' >"$root/images/pxeboot/initrd.img"

xorriso -as mkisofs -quiet -R -J -V fixture-coreos -o "$work/coreos-fixture.iso" "$root"
gzip -9 -n -c "$work/coreos-fixture.iso" >"$here/coreos-fixture.iso.gz"
