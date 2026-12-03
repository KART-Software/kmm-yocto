#!/bin/bash
# ota-pack.sh — ビルドしたイメージ (.wic.bz2) から、機体の画面 (kmm-console) で入れる更新のファイルを作る
#
#   ./scripts/ota-pack.sh <image.wic.bz2> [出力のファイル]
#
# 出力 (既定: イメージと同じ場所の <機種>-<版>.ota) は tar で、次の順に並ぶ。
# 機体の kmm-console はこの順で受け取りながら書くので、順番を変えないこと:
#   manifest.txt  FORMAT=1 / MACHINE / VERSION / IMAGE / CREATED / BOOT_SIZE / BOOT_SHA256 / ROOT_SIZE / ROOT_SHA256
#   boot.img.gz   BOOT の面 (p1) のイメージ
#   root.img.gz   rootfs の面 (p5) のイメージ。ラベルと UUID は、機体が書き込み先の面に合わせて付け直す
#
# 機種は rootfs の /etc/hostname (= Yocto の MACHINE)。版は rootfs の /etc/buildinfo の meta-kart の行
# (ブランチとコミット)、無ければイメージのファイルの日時。
# 更新のファイルにはイメージの中身がそのまま入るので、イメージと同じく公開しないこと (README の License)。
set -euo pipefail

image=${1:-}
[ -n "$image" ] && [ -f "$image" ] || { echo "使い方: $0 <image.wic.bz2> [出力のファイル]" >&2; exit 1; }
missing=""
for cmd in bunzip2 fdisk gzip sha256sum debugfs tar; do
    command -v "$cmd" >/dev/null 2>&1 || missing="$missing $cmd"
done
[ -z "$missing" ] || { echo "ERROR: 必要なコマンドが無い:$missing" >&2; exit 1; }
GZ=(gzip -6)
if command -v pigz >/dev/null 2>&1; then GZ=(pigz -6); fi

work=$(mktemp -d /tmp/ota-pack.XXXXXX)
trap "rm -rf '$work'" EXIT

echo "==> [1/4] イメージからパーティションを取り出しています ($(basename "$image"))"
bunzip2 -kc "$image" > "$work/image.wic"
# fdisk の Sectors 列はブートフラグ '*' の有無で位置がずれるので補正して読む (scripts/ab.sh と同じ)
wic_sectors() { fdisk -l "$work/image.wic" | awk -v p="wic$1 " 'index($0,p){ if ($2=="*") print $5; else print $4; exit }'; }
wic_start()   { fdisk -l "$work/image.wic" | awk -v p="wic$1 " 'index($0,p){ if ($2=="*") print $3; else print $2; exit }'; }
bs=$(wic_start 1); bn=$(wic_sectors 1); rs=$(wic_start 5); rn=$(wic_sectors 5)
[ -n "$bs" ] && [ -n "$rs" ] && [ "$bn" -gt 16384 ] || { echo "ERROR: i.MX の A/B レイアウトのイメージではない" >&2; exit 1; }
dd if="$work/image.wic" of="$work/boot.img" bs=512 skip="$bs" count="$bn" status=none
dd if="$work/image.wic" of="$work/root.img" bs=512 skip="$rs" count="$rn" status=none
rm -f "$work/image.wic"

echo "==> [2/4] 機種と版を読んでいます"
machine=$(debugfs -R 'cat /etc/hostname' "$work/root.img" 2>/dev/null | tr -d '[:space:]')
[ -n "$machine" ] || { echo "ERROR: rootfs の /etc/hostname が読めない" >&2; exit 1; }
buildinfo=$(debugfs -R 'cat /etc/buildinfo' "$work/root.img" 2>/dev/null || true)
rev=$(printf '%s\n' "$buildinfo" | sed -n 's/^meta-kart *= *\([^ ]*\).*/\1/p' | head -n 1)
if [ -n "$rev" ]; then
    version="${rev%%:*}-$(printf '%s' "${rev#*:}" | cut -c1-7)"
    if printf '%s\n' "$buildinfo" | grep -q '^meta-kart .*modified'; then version="$version+modified"; fi
else
    version=$(date -r "$image" +%Y%m%d-%H%M)
fi
version=$(printf '%s' "$version" | tr '/' '_')
created=$(date -r "$image" --iso-8601=seconds)
echo "    機種 $machine、版 $version (イメージの日時 $created)"

echo "==> [3/4] 大きさと sha256 を計算して、圧縮しています"
boot_size=$(stat -c %s "$work/boot.img"); boot_sum=$(sha256sum "$work/boot.img" | cut -d' ' -f1)
root_size=$(stat -c %s "$work/root.img"); root_sum=$(sha256sum "$work/root.img" | cut -d' ' -f1)
"${GZ[@]}" -c "$work/boot.img" > "$work/boot.img.gz"
"${GZ[@]}" -c "$work/root.img" > "$work/root.img.gz"
cat > "$work/manifest.txt" <<EOF
FORMAT=1
MACHINE=$machine
VERSION=$version
IMAGE=$(basename "$image")
CREATED=$created
BOOT_SIZE=$boot_size
BOOT_SHA256=$boot_sum
ROOT_SIZE=$root_size
ROOT_SHA256=$root_sum
EOF

echo "==> [4/4] 1 つのファイルにまとめています"
out=${2:-"$(dirname "$image")/${machine}-${version}.ota"}
tar -C "$work" --format=ustar --owner=0 --group=0 --numeric-owner -cf "$out" \
    manifest.txt boot.img.gz root.img.gz
echo "    $out ($(( $(stat -c %s "$out") / 1000000 )) MB)"
sed 's/^/    /' "$work/manifest.txt"
