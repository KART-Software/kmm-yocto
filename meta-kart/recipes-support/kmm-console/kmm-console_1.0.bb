SUMMARY = "Browser console for this ECU (kmm), reachable over Tailscale only"
DESCRIPTION = "kmm-console has two pages: Update shows the Linux / M-core / SPL A/B state and installs \
an update file (.ota, made by scripts/ota-pack.sh) through the ab command, and LTE shows the LTE \
dongle's state and sets it up through the lte command. It is socket-activated on tailscale0:80 after \
the GUI is up and exits when idle, so it costs nothing at boot."
LICENSE = "PolyForm-Noncommercial-1.0.0"
LIC_FILES_CHKSUM = "file://${COMMON_LICENSE_DIR}/PolyForm-Noncommercial-1.0.0;md5=fa4f6eb8206bcfb6954542687e669418"

# Go のソースは files/kmm-console (標準ライブラリだけ。画面の HTML / JS / CSS は中に埋め込む)。
# go.bbclass は ${S}/src/${GO_IMPORT} に置かれたソースを組む
SRC_URI = " \
    file://kmm-console;subdir=gosrc/src \
    file://kmm-console.socket \
    file://kmm-console.service \
"
S = "${WORKDIR}/gosrc"
GO_IMPORT = "kmm-console"
GO_INSTALL = "${GO_IMPORT}"

inherit go-mod systemd

# Go の共有ライブラリ (go-runtime の libstd.so、数 MB) を引かず、1 本で完結させる
GO_DYNLINK:aarch64 = ""

SYSTEMD_SERVICE:${PN} = "kmm-console.socket"

do_install:append() {
    install -d ${D}${systemd_system_unitdir}
    install -m 0644 ${WORKDIR}/kmm-console.socket ${WORKDIR}/kmm-console.service ${D}${systemd_system_unitdir}/
}

FILES:${PN} += "${systemd_system_unitdir}/kmm-console.socket ${systemd_system_unitdir}/kmm-console.service"
# 中身の操作はすべて ab (ab-tools) と lte (lte-tools) に頼む
RDEPENDS:${PN} = "ab-tools lte-tools"
# ab は i.MX の A/B 用
COMPATIBLE_MACHINE = "(imx-generic-bsp)"
