# exiftool-go

[English](README.md)

本物の [ExifTool](https://exiftool.org/) を Go から使うためのライブラリと CLI です。ホストに Perl・ExifTool・cgo は不要です。

ExifTool と Perl を [zeroperl](https://github.com/6over3/zeroperl) で WebAssembly にコンパイルし、Pure Go のランタイム [wazero](https://github.com/tetratelabs/wazero) でプロセス内で実行します。メタデータの解析と書き込みは ExifTool 自身が行うので、対応形式や挙動は ExifTool と同じです。

<img width="1915" height="910" alt="exiftool-go" src="https://github.com/user-attachments/assets/858cac94-806a-4acb-9145-bb1b0a99cd39" />

- Pure Go。Go が動く環境ならクロスコンパイル可能
- WebAssembly モジュールを埋め込んだ単一バイナリ
- 同梱バージョンは [`internal/wasmperl/assets/manifest.json`](internal/wasmperl/assets/manifest.json) に記録（現在 ExifTool 13.69、Perl 5.42.0）

同梱の ExifTool を更新するには、Go モジュールを更新してアプリを再ビルドするか、CLI バイナリを差し替えてください。OS 側の ExifTool を更新しても変わりません。実行中のバージョンは `eng.Version()` または `exiftool-go -ver` で確認できます。

## ライブラリ

```sh
go get github.com/yashikota/exiftool-go/v2
```

```go
import "github.com/yashikota/exiftool-go/v2"

ctx := context.Background()

eng, err := exiftool.New(ctx, exiftool.Config{})
if err != nil {
	log.Fatal(err)
}
defer eng.Close()

// 読み取り
doc, err := eng.ReadFile(ctx, "photo.jpg", exiftool.ReadOptions{})
if err != nil {
	log.Fatal(err) // ExifTool が処理できなかった場合は *exiftool.Error
}
for _, tag := range doc.Tags {
	fmt.Printf("[%s] %s = %s\n", tag.Group1, tag.Name, tag)
}
if model, ok := doc.Get("EXIF:Model"); ok {
	fmt.Println(model.String())
}

// 別ファイルに書き出し
res, err := eng.WriteFile(ctx, "photo.jpg", "out.jpg", []exiftool.Edit{
	exiftool.Set("XMP:Subject", []string{"alpha, beta", "gamma"}),
	exiftool.Set("Artist", "Me"),
	exiftool.Delete("GPS:all"),
}, exiftool.WriteOptions{})

// その場で更新
res, err = eng.UpdateFile(ctx, "photo.jpg", []exiftool.Edit{exiftool.Add("XMP:Subject", "delta")}, exiftool.WriteOptions{})
fmt.Println(res.Changed, res.Warnings)
```

### 読み取り

`ReadFile` は `Document` を返します。

- `Tags` はファイル内の出現順です。各 `Tag` は `Name`、グループ（`EXIF` などの `Group0`、`ExifIFD` などの `Group1`）、`Value` を持ちます。異なるグループの同名タグはすべて残り、`Key` で区別できます。
- `Value` はデータの構造を保ちます。`string`、リストは `[]any`、構造体は `map[string]any`（`ReadOptions.Struct`）、バイナリは `Binary` です。数値も文字列として、ExifTool が整形した通りの桁で返ります。表示用には `Tag.String()` と `Tag.Strings()` を使います。
- `File` はホスト上のファイル名・サイズ・モード・更新日時です。
- `Warnings` と `Errors` は ExifTool の診断です。タグの選択とは独立に収集され、エラーがあれば部分的な `Document` と一緒に `*exiftool.Error` も返ります。

`ReadOptions` ではタグの選択（`Tags`・`Exclude`。ExifTool のグループ指定やワイルドカードが使えます）、機械処理向けの値（`Raw`、`-n` 相当）、バイナリデータ（`Binary`）、構造体（`Struct`）を指定できます。その他の [ExifTool API オプション](https://exiftool.org/ExifTool.html#Options) は `APIOptions` で渡せます。ただしセッションを使い回すため、Perl コードとして実行されるもの（`Filter`・`FilterW`）、独自に出力するもの（`Verbose`・`HtmlDump` など）、上記のフィールドと競合するものは `ErrUnsupportedOption` で拒否します。

### 書き込み

編集は1回の書き込みに対して予約されます（後の `Set` や `Delete` は同じタグへの予約済みの値を破棄します）。`Set`・`Delete`・`Add`・`Remove`（後の 2 つはリストの要素操作）があります。値には文字列、数値、真偽値、`time.Time`、バイナリ用の `[]byte`、リスト用のスライス、構造体用の map を使えます。

- `WriteFile(src, dst)` は `src` を変更しません。`Overwrite` を指定しない限り `dst` が既に存在するとエラーです。
- `UpdateFile(path)` はファイルをその場で更新します。変更がなければファイルには触れません。
- ExifTool は出力先と同じディレクトリのステージングファイルに直接書き込み、同期後にリネームで置き換えます。新しいファイルが完全な形で置かれるか、元のファイルがそのまま残るかのどちらかです。データ全体をメモリに載せることもありません。置き換えられたファイルは新しいファイルで、内容・権限ビット・（`PreserveModTime` 指定時の）更新日時以外は引き継がれず、ハードリンク先には古い内容が残ります。ファイル自体の属性を表すタグ（`FileName`・`FileModifyDate` など）は編集できません。
- ExifTool が変更すべきものを見つけなかった場合（JPEG に PDF タグを指定した場合など）、`WriteResult.Changed` は false です。警告は `WriteResult.Warnings` に入ります。
- `PreserveModTime` で元ファイルの更新日時を保持します（`-P` 相当）。

> **PDF のメタデータは安全に消去されません。** [ExifTool は PDF のメタデータを追記方式で更新します](https://github.com/exiftool/exiftool/blob/13.69/html/TagNames/PDF.html)。タグを削除しても、現在のメタデータ表示から消えるだけで、以前の値が出力 PDF 内に残り、復元できることがあります。`-overwrite_original` を指定しても同様です。PDF の墨消しやサニタイズに ExifTool-Go 単体を使用しないでください。

### v1 からの移行

v2 は API を一新しています。v1 のパッケージ `github.com/yashikota/exiftool-go/pkg/exiftool` は v1 のタグで引き続き使えます。移行するには `github.com/yashikota/exiftool-go/v2` を import してください。`ReadMetadata` は `ReadFile` に、`WriteMetadata`・`SetTag` は `[]Edit` を受け取る `WriteFile`・`UpdateFile` になり、`New` は context と `Config` を受け取ります。

### Engine

- `New` はモジュールを一度だけコンパイルし（数秒）、セッションを起動します。`Config.CacheDir` を指定するとコンパイル結果をディスクに保存し、以降のプロセスは約 1 秒で起動します。
- `Engine` は並行利用できます。`Config.MaxSessions` で並列に動かす ExifTool インタプリタ数を指定します（既定 1、1 つあたり数十 MiB）。同じ出力先パスへの操作は 1 つの Engine 内で直列化されます。`Config.MaxMemory` でインタプリタごとのメモリ上限を、`Config.MaxResponseBytes` でホスト側に保持する1応答の上限を指定できます（既定 64 MiB）。
- すべての操作は `context.Context` を受け取ります。キャンセルすると ExifTool の実行が中断され、そのセッションは破棄・再生成されます。
- `Close` は新しい操作を拒否し、実行中の操作を待ってからすべてを解放します。以降の呼び出しは `ErrClosed` を返します。
- ExifTool はホストの時計を使います（テスト用に `Config.Now` で差し替え可能）。サンドボックスにはタイムゾーンデータベースがないため、ローカル時刻は UTC です。
- ファイルはコピーせず、本来のファイル名のまま、現在の操作のファイルだけを見せる仮想ファイルシステム経由で ExifTool に渡します。

## CLI

[Releases](https://github.com/yashikota/exiftool-go/releases) からバイナリをダウンロードするか、

```sh
go install github.com/yashikota/exiftool-go/v2/cmd/exiftool-go@latest
```

`exiftool-go` は ExifTool のコマンドラインアプリケーションそのもので、同じ引数を受け付けます。

```sh
exiftool-go photo.jpg
exiftool-go -j -G photo.jpg
exiftool-go -overwrite_original -Author="Me" document.pdf
exiftool-go -o out.pdf -Title="Title" document.pdf
exiftool-go -r -ext jpg -p '$FileName $DateTimeOriginal' photos/
exiftool-go -stay_open True -@ -
```

- ホストのファイルシステムがそのまま見え、作業ディレクトリもカレントディレクトリになるため、相対パス・`-@ ARGFILE`・`-stay_open` はネイティブの exiftool と同じように動きます。Windows ではドライブ `C:\` が ExifTool からは `/C` に見えるため、出力中のパスは `/C/Users/...` の形になります。
- Windows では、明らかにパスである引数を変換します。ドライブからの絶対パス、`-o`・`-tagsFromFile`・`-@` の引数、`-TAG<=FILE`、バックスラッシュを含む既存の相対パスです。標準入力から読む引数ファイルにも同じ変換を行います。ディスク上の引数ファイルではスラッシュ区切りを使ってください。
- コンパイル済みモジュールはユーザーのキャッシュディレクトリに保存され、2 回目以降は約 1 秒で起動します。保存先は `EXIFTOOL_GO_CACHE_DIR` で変更でき、`off` で無効化できます。
- `HOME`（ユーザーのホームディレクトリ）と `EXIFTOOL_HOME` を ExifTool に渡すので、そこにある `.ExifTool_config` が使われます。

## WebAssembly モジュールのビルド

```sh
./build/build.sh   # Docker が必要
```

`exiftool.wasm`、対応する `exiftool` スクリプト、`manifest.json` を `internal/wasmperl/assets` に出力します。3 つのファイルが同じビルドに由来することはテストで検証します。GitHub Actions の "Build WASM" ワークフローでも同じものを生成できます。

## クレジット

- [ExifTool](https://exiftool.org/) by Phil Harvey
- [zeroperl](https://github.com/6over3/zeroperl) by 6over3
- [wazero](https://github.com/tetratelabs/wazero) by Tetrate
