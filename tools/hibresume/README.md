# hibresume — hibernation 像からの SPL 直接復帰 (実験、dev/hibernation)

Linux の hibernation 像 (swsusp、非圧縮) を **SPL が eMMC から DDR へ読み、BL31 の後に
EL2 で走るトランポリンがページを本来の物理アドレスへ散布してカーネルの `cpu_resume` へ
跳ぶ**。resume カーネル (通常の hibernation 復帰で一度まるごと起動するブートカーネル) を
省く。実測 (core-image-minimal、像 193MB): SPL バナー → userspace 継続 1.81s。

構成要素:

| ファイル | 役割 |
|---|---|
| `meta-kart/recipes-bsp-imx/u-boot/files/0008-imx8mp-debix-spl-hibresume.patch` | SPL 側 (`spl_hibresume.c`): 像の検証・DDR staging への DMA 読み・トランポリン読込・BL33 シムの差し替え |
| `.../0009-imx8mp-debix-spl-hibresume-early.patch` | 判定を FIT ロード前へ。像が有効なら kernel loadable をスキップ (`board_spl_fit_skip_loadable`) |
| `start.S` / `main.c` / `link.ld` | EL2 トランポリン (0x50000000 常駐、4KB): 恒等マップで MMU on → 散布 → GIC 有効化 → `cpu_resume` |
| `build.sh` | トランポリンのビルド (kas コンテナ内) |
| `hibseq2.sh` | 板上で像を作る (rotational=1 の連続割当スワップ、`hibernate=nocompress`、boot_os=no) |
| `kas/imx8mp-hibernation.yml` | 実験構成 (bootargs、パッチ注入) |

配置 (現状は手動): トランポリンは resume パーティション (p6) 先頭 +1GB (LBA 0x60A000) に
raw で置く (`dd of=/dev/mmcblk2 bs=512 seek=6332416`)。falcon 経路 (`boot_os=yes`) でのみ
発動し、像なし・検証失敗は通常 falcon 起動へフォールバックする。

既知の制約: U-Boot proper を通らないため、SPL が初期化しない周辺 (Ethernet 等) は復帰後に
死ぬ。GIC の有効化ビットは Linux 実機採取値を `main.c` に埋め込んでいる。カーネル像は同じ
ビルドのカーネルでのみ有効 (`cpu_resume` の PA は像の `ttbr1_el1` から算出)。
