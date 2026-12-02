SUMMARY = "lte: show the LTE dongle's state and set its APN"
DESCRIPTION = "The lte command finds a known USB LTE dongle (SIMCom SIM7672G) by its USB IDs, \
reads its state over the AT port (registration, network, signal, data address) and writes the \
APN and authentication into the dongle (lte status / set / at). The settings stay in the dongle. \
kmm-console's LTE page calls this command."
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

# ドングル (SIM7672G) は USB の cdc_acm (AT の口) と cdc_ether (データ通信、ECM) で見える
RRECOMMENDS:${PN} = "kernel-module-cdc-acm kernel-module-cdc-ether"
