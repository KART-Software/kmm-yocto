#!/bin/sh
# EL2 トランポリン (hibresume.bin) のビルド。kas コンテナ内で実行する:
#   kas-container shell kas/imx8mp-dev.yml:kas/imx-emmc-ab.yml:kas/imx8mp-falcon.yml:kas/imx8mp-hibernation.yml \
#       -c /work/tools/hibresume/build.sh
# カーネルレシピの native sysroot にある aarch64 gcc/binutils を使う (ホストの
# sysroots-components 直下のバイナリは ELF interp が無く実行できない)。
set -e
NB=$(ls -d /work/build/tmp/work/imx8mp_debix-poky-linux/linux-fslc-imx/*/recipe-sysroot-native/usr/bin/aarch64-poky-linux | head -n 1)
export PATH=$NB:$PATH
cd "$(dirname "$0")"
aarch64-poky-linux-gcc -O2 -ffreestanding -nostdlib -nostartfiles -fno-builtin -fno-stack-protector -fno-pic -fno-pie \
  -mgeneral-regs-only -ffixed-x18 -mstrict-align -Wall -Wno-builtin-declaration-mismatch -static \
  -Wl,--build-id=none -Wl,-T,link.ld -o hibresume.elf start.S main.c
aarch64-poky-linux-objcopy -O binary hibresume.elf hibresume.bin
# SIMD 命令が混ざると EL2 で FP トラップ (CPTR_EL2) になり得るので 0 を確認
n=$(aarch64-poky-linux-objdump -d hibresume.elf | grep -c 'fmov\|ldr	q\|str	q\|ldp	q\|ldr	d[0-9]\|str	d[0-9]')
[ "$n" = 0 ] || { echo "SIMD insns found: $n" >&2; exit 1; }
echo "hibresume.bin: $(stat -c %s hibresume.bin) bytes (SPL は 16 セクタ = 8192B まで読む)"
