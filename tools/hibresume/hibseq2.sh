#!/bin/sh
# 復帰済み/稼働中 Linux で: printk=7 + TICK 印字を仕込み、順次割当スワップに nocompress 像を書いて reboot
sync; echo 3 > /proc/sys/vm/drop_caches
grep -q "hibernate=nocompress" /proc/cmdline || { echo "GATE: hibernate=nocompress が無い"; exit 1; }
swapoff -a 2>/dev/null; echo 1 > /sys/block/mmcblk2/queue/rotational
mkswap /dev/mmcblk2p6 >/dev/null 2>&1 && swapon /dev/mmcblk2p6 || { echo "GATE: swapon 失敗"; exit 1; }
echo 0 > /sys/power/image_size
kill $(cat /dev/shm/tick-pid 2>/dev/null) 2>/dev/null
setsid sh -c 'while :; do echo "TICK up=$(cut -d" " -f1 /proc/uptime)" > /dev/console; usleep 200000 2>/dev/null || sleep 0.2; done' >/dev/null 2>&1 </dev/null & echo $! > /dev/shm/tick-pid
echo "hib-marker-$(date +%s)" > /dev/shm/hib-marker; sleep 100000 </dev/null >/dev/null 2>&1 & echo $! > /dev/shm/hib-pid
fw_setenv boot_os no; sync
echo "env: $(fw_printenv boot_os bootcmd 2>&1 | tr '\n' ' ')  swap: $(awk 'NR==2{print $1,$3"kB"}' /proc/swaps) rot=$(cat /sys/block/mmcblk2/queue/rotational) marker=$(cat /dev/shm/hib-marker)"
[ "$(fw_printenv -n boot_os)" = no ] || { echo "GATE: boot_os != no"; exit 1; }
echo 7 > /proc/sys/kernel/printk
echo reboot > /sys/power/disk; sync
for t in 1 2 3; do wc=$(cat /sys/power/wakeup_count); echo "$wc" > /sys/power/wakeup_count 2>/dev/null && break; sleep 0.3; done
echo "FIRING hibernate (mode=$(cat /sys/power/disk) printk=$(cut -f1 /proc/sys/kernel/printk))"
nohup sh -c 'echo disk > /sys/power/state' >/dev/shm/hib-state.log 2>&1 &
