# 実験 (dev/hibernation): core-image-minimal を falcon/eMMC A/B 構成で使うとき、wic が同梱する
# falcon-a/b.itb・u-boot.itb(IMAGE_BOOT_FILES)と env 領域の uboot-env.bin(WKS rawcopy)の
# deploy に依存することを宣言する。kart-image.bb と同じ仕掛け(kas/imx8mp-falcon.yml が
# WIC_EXTRA_DEPENDS に falcon-itb:do_deploy を append する)。これが無いと deploy に残った
# 古い itb を wic が拾う(実測: 旧 bootargs の falcon.itb が同梱された)。
WIC_EXTRA_DEPENDS ?= ""
WIC_EXTRA_DEPENDS:imx-generic-bsp = "uboot-env:do_deploy"
do_image_wic[depends] += "${WIC_EXTRA_DEPENDS}"
