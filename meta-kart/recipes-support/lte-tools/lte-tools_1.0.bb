SUMMARY = "lte: show the LTE dongle's state and set its APN"
DESCRIPTION = "The lte command finds a known USB LTE dongle (SIMCom SIM7672G, Quectel EG25-G = \
SORACOM Onyx) by its USB IDs, reads its state over the AT port (registration, network, signal, \
data address) and sets it up for this board: ECM and auto connect if needed, then the APN and \
authentication (lte status / set). The settings stay in the dongle."
LICENSE = "PolyForm-Noncommercial-1.0.0"
LIC_FILES_CHKSUM = "file://${COMMON_LICENSE_DIR}/PolyForm-Noncommercial-1.0.0;md5=fa4f6eb8206bcfb6954542687e669418"

# Go のソースは files/lte (標準ライブラリだけ。外から取ってくる依存は無い)。
# go.bbclass は ${S}/src/${GO_IMPORT} に置かれたソースを組む
SRC_URI = "file://lte;subdir=gosrc/src"
S = "${WORKDIR}/gosrc"
GO_IMPORT = "lte"
GO_INSTALL = "${GO_IMPORT}"

inherit go-mod

# Go の共有ライブラリ (go-runtime の libstd.so、数 MB) を引かず、1 本で完結させる
GO_DYNLINK:aarch64 = ""

# ab と並べて /usr/sbin に置く (go.bbclass は ${bindir} に入れる)
do_install:append() {
    install -d ${D}${sbindir}
    mv ${D}${bindir}/lte ${D}${sbindir}/lte
    rmdir --ignore-fail-on-non-empty ${D}${bindir}
}

# AT の口は SIM7672G が cdc_acm、Onyx (EG25-G) が option (usb_wwan はその依存)。データ通信はどちらも ECM の cdc_ether
RRECOMMENDS:${PN} = "kernel-module-cdc-acm kernel-module-option kernel-module-cdc-ether"
