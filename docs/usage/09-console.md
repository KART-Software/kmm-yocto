# 9. ブラウザの画面(kmm-console)と LTE のドングル

機体は、ブラウザから見て操作できる画面 `kmm-console` を持つ(i.MX のイメージ)。SSH やコマンドを
知らなくても、Linux・M コア・SPL の更新と、LTE のドングルの設定ができる。中身の操作は機体の
`ab` と `lte` に任せていて、画面でできることは [04-ab-updates.md](04-ab-updates.md) のコマンドと同じ。

## 開き方

Tailscale につながった PC のブラウザで `http://<機体の Tailscale の IP か名前>/` を開く。

- 待ち受けるのは Tailscale の口(tailscale0)の 80 番だけ。LAN や LTE の側からは開けない。
  誰が開けるかは Tailscale の ACL で決める(画面自身にログインは無い)
- 画面が出てから待ち受けを始め、開かれたときだけ起動する。10 分使われなければ止まる
  (`kmm-console.socket` / `kmm-console.service`)。起動の速さには関わらない
- IP アドレスか、機体のホスト名、その Tailscale の名前(`<ホスト名>.<tailnet>.ts.net`)で開く。
  ほかの名前で開くと断られる

上の帯で **Update** と **LTE** のページを切り替える。

## Update のページ(A/B)

左に今の状態(Linux・M コア・SPL の面)と操作のボタン、右に `ab status` の項目が並ぶ。

### Linux を更新する

1. PC で、ビルドしたイメージから更新のファイルを作る:

   ```bash
   ./scripts/ota-pack.sh build/tmp/deploy/images/imx8mp-debix/kart-image-imx8mp-debix-emmc.wic.bz2
   # → 同じ場所に <機種>-<版>.ota (約 160MB)
   ```

   `.ota` は tar で、目録(機種・版・大きさ・sha256)、BOOT の面、rootfs の面が入る。イメージの
   中身そのものなので、イメージと同じく公開しない
2. 画面でファイルを選ぶ。機種・版・作った日時が出る。**Check only** は書かずに中身だけ確かめる
3. **Write to slot X**: 動いていない側の面に書く(約 80 秒)。rootfs は書いたあと読み戻して
   sha256 を照合し、面のラベル(`roota` / `rootb`)を付ける。動いている面はそのまま
4. **Reboot and try slot X**: 再起動して、書いた面を試す
5. 確かめて **Commit slot X**。健全性の確認に通れば確定する。確定しないまま再起動すると、
   SPL が元の面に戻す

違う機種の `.ota` や、壊れた `.ota` は、面に書く前(目録と BOOT の照合)で止まる。rootfs の照合で
止まった場合は、空いている面が書きかけで残るが、動いている面と確定は変わらない。

### M コア・SPL を更新する

- **M core**: `m7-fw.img` を選んで書く(`ab mcore update`)。次の起動で 1 回だけ試し、キープアライブが
  届き続ければ自動で確定、届かなければ元の面に戻る
- **SPL**: `imx-boot` を選んで書く(`ab spl update`)。今の A を B に退避してから A に書き、次の起動から
  使う。書く前に、この機体の device tree を含むことと、A/B に対応した SPL であることを確かめる。
  **SPL は出どころの確かな(ビルドした)ファイルだけを書く。** 形は正しいが動かない SPL は防げず、
  起動しなくなったら [08-recovery.md](08-recovery.md) の手順になる

## LTE のページ

USB の LTE ドングルの状態(登録・網・電波・データ通信の IP)と、ドングルに入っている APN と認証を
出す。対応しているドングルは SIMCom SIM7672G と SORACOM Onyx(Quectel EG25-G)。ドングルは Type-A の
上段に挿す。

APN を変えるには、入力欄に値を入れて **Apply and restart the modem** を押す。

- このボードで使うための設定(ECM・自動接続)が足りなければ、APN と一緒に直す。出荷時のままの
  ドングルも、これ 1 回で使えるようになる
- 設定は**ドングルの中**に残る(ボードや SIM ではない)。ドングルを別の機体に挿し替えても、
  ボードを書き換えても、そのまま
- 再起動のあと、状態が Connected になれば使える(SIM7672G は数秒、Onyx は 30 秒ほど)。
  Denied になるか、2 分たってもつながらなければ、APN・認証・SIM のどれかが合っていない

## コマンドで LTE を設定する(lte)

画面と同じことを、機体のコマンド `lte` でできる:

```bash
lte status                      # 状態と設定を KEY=VALUE で (--json も)
lte set --apn <APN> [--ip ipv4v6|ipv4|ipv6] [--auth none|pap|chap] [--user U] [--pass P] [--wait]
```

- `lte set` は、足りない設定を直し、APN と認証を書いて読み戻してから、モジュールを再起動する。
  全部済んでいれば何もしない。`--wait` は、ボードから通信できるようになるか、網に断られるまで
  経過を出す(断られたときと時間切れは終了コード 1)
- `LTE_CONNECTED=1` は、登録されてデータ通信の IP があり、ボードのネットの口にアドレスが付いている
  ことを表す。`LTE_SETUP_MISSING` に、足りない設定の名前が出る
- ドングルは USB の ID で探すので、`/dev/ttyACM*` や `/dev/ttyUSB*` の番号は気にしなくてよい
