SUMMARY = "Browser UI for the A/B slots (ab), reachable over Tailscale only"
DESCRIPTION = "ab-web shows the Linux / M-core / SPL A/B state and installs an update file \
(.ota, made by scripts/ota-pack.sh) by streaming it into the inactive slot through ab. \
It is socket-activated on tailscale0:80 and exits when idle, so it costs nothing at boot."
LICENSE = "PolyForm-Noncommercial-1.0.0"
LIC_FILES_CHKSUM = "file://${COMMON_LICENSE_DIR}/PolyForm-Noncommercial-1.0.0;md5=fa4f6eb8206bcfb6954542687e669418"

# Go のソースは files/ab-web (標準ライブラリだけ。外から取ってくる依存は無い)。
# go.bbclass は ${S}/src/${GO_IMPORT} に置かれたソースを組む
SRC_URI = " \
    file://ab-web;subdir=gosrc/src \
    file://ab-web.socket \
    file://ab-web.service \
"
S = "${WORKDIR}/gosrc"
GO_IMPORT = "ab-web"
GO_INSTALL = "${GO_IMPORT}"

inherit go-mod systemd

# Go の共有ライブラリ (go-runtime の libstd.so、数 MB) を引かず、1 本で完結させる
GO_DYNLINK:aarch64 = ""

SYSTEMD_SERVICE:${PN} = "ab-web.socket"

do_install:append() {
    install -d ${D}${systemd_system_unitdir}
    install -m 0644 ${WORKDIR}/ab-web.socket ${WORKDIR}/ab-web.service ${D}${systemd_system_unitdir}/
}

FILES:${PN} += "${systemd_system_unitdir}/ab-web.socket ${systemd_system_unitdir}/ab-web.service"
# 中身の操作はすべて ab (ab-tools) に頼む。書いた rootfs のラベルは ab が tune2fs で付ける
RDEPENDS:${PN} = "ab-tools e2fsprogs-tune2fs"
COMPATIBLE_MACHINE = "(imx-generic-bsp)"
