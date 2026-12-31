# ordering-bugs

[English](README.md) | 日本語

Go のサービスから、特定の順番で出来事が起きたときだけ現れるバグを探すツールである。メッセージが2回届く、応答が失われる、トランザクションが再実行される、予約が間の悪いときに期限切れになる、コードの定数と Terraform の値が合わない、といった場合を扱う。見つけたバグは1つずつ実際のコードで確かめ、回帰テストとして残す。

対象は Google Cloud（Spanner、Pub/Sub、BigQuery、Cloud Run、GKE）で動かす Go と Terraform のコードである。ツールを動かすのに必要なのは Go 1.25 以降と git、それに [Claude Code](https://code.claude.com) か [GitHub Copilot](#github-copilot-で使う) だけである。対象の `go.mod` の `go` の行は 1.22 以降でなければならない。

## 仕組み

1. 常に成り立つべきことを人が書く。たとえば「G1: 注文が二重に課金されることはない」と書く。このツールではこれを「保証」と呼ぶ。
2. ツールが1つの流れのコードを短い形にまとめ、Claude がそれを1回読む。
3. Claude が、疑わしいバグの一覧と関数1つを書く。一覧にはバグごとに出来事の列と小さな修正が付く。関数は出来事の列を実際のサービスで再現し、どの保証が破れたかを返す。
4. ここから先は AI を使わない。ツールはリポジトリの一時的な写しに修正を当て、今のコードで保証が破れ、そのバグの修正だけで直るものだけを残す。列が合わなければ、合う列を探す。次に、全部の修正を当てたコードで、ランダムな列を何万通りも試す。新しいコードに届いた列をもとに、次の列を作る。最後にテストと報告書を書く。

破れる列が残った場合や、確定できないバグがある場合は、同じ会話の中で Claude に結果を渡し、答えを直させる。Claude を呼ぶのは最大4回である。コードを送るのは1回だけで、2回目からはプロンプトキャッシュから読む。

## 使い方

シェルからプラグインを入れる。

```
claude plugin install ordering-bugs --marketplace hirunefu/ordering-bugs
```

Go のモジュールのルートディレクトリで Claude Code を起動し、次のように呼ぶ。

```
/ordering-bugs:ordering-bugs GUARANTEES.md terraform ./services/orders/...
```

引数は、保証を書いたファイル、設定のファイルかディレクトリ、Go のパッケージのパターンである。パッケージのパターンは `./` で始める。そこから import している同じモジュールのパッケージは自動で加わる。

プラグインを使わずに、シェルから直接動かすこともできる。

```
go run <このリポジトリ>/skills/ordering-bugs/scripts/ordering.go find GUARANTEES.md terraform ./services/orders/...
```

約4,000行の Go で2〜6分かかる。`ordering/REPORT.md`、`ordering/bugs_test.go` と、Claude が書いた2つのファイルができる。元のコードは変えない。テストはバグを直すまで失敗する。試すときは小さな例題の [`examples/shop`](examples/shop) を使える。

保証は日本語で書いてもよい。例題には日本語で書いた [`GUARANTEES.ja.md`](examples/shop/GUARANTEES.ja.md) もあり、2回試して、2回とも2つのバグを確定できた。大きなコードでは英語の保証でしか試していない。報告書は英語で出る。

`find` の主なオプションは次のとおり。

| オプション | 既定値 | 内容 |
|---|---|---|
| `-model` | `sonnet` | 使うモデル。呼び出す側の Claude Code のモデルには合わせない |
| `-effort` | `low` | effort の指定 |
| `-calls` | 4 | Claude を呼ぶ回数の上限 |
| `-seconds` | 20 | ランダムな列を試す秒数 |
| `-dir` | `ordering` | 結果を書くディレクトリ |
| `-log` | なし | Claude への依頼と答えを残すディレクトリ |

サービスをテストの中で組み立てられることが前提である。データベース、キュー、外部の呼び出しには、代わりになるフェイクが要る。なければ先に用意する。フェイクがないと、ツールは出来事を再現できない。

どこから始めるか迷ったら、`/ordering-bugs:ordering-survey` を使う。状態を変える流れを一覧にして順位を付け、よくある誤りを10項目確かめ、保証の下書きを作る。これは自作の試験用リポジトリで1回試しただけである。3分、定価で1.08ドルかかり、疑わしい問題の一覧には、仕込んだ8つのバグが全部入っていた。

## GitHub Copilot で使う

Claude Code がなくても使える。Copilot 自身がコードを読んで疑わしいバグの一覧を書き、ツールが同じ方法で確かめる。

Copilot ではまだ動かしていない。入れ方は [Copilot CLI](https://docs.github.com/en/copilot/how-tos/copilot-cli/customize-copilot/plugins-finding-installing) と [VS Code](https://code.visualstudio.com/docs/copilot/customization/agent-plugins) の公式文書に従って書いた。代わりに、Claude Code の Sonnet 5.6（effort は `medium`）に同じスキルの手順を自分で実行させ、[計測の結果](#計測の結果)の題材2つで2回ずつ試した。4回とも、わざと入れた10個のバグを全部見つけ、誤報はなかった。1回あたり3〜5分、費用は定価で平均0.55ドルだった。

Copilot CLI ではシェルからプラグインを入れる。

```
copilot plugin marketplace add hirunefu/ordering-bugs
copilot plugin install ordering-bugs@ordering-bugs
```

VS Code では、コマンドパレットで「Chat: Install Plugin from Source」を実行し、`https://github.com/hirunefu/ordering-bugs` を入力する。組織の設定でプラグインを使えない場合は、スキルをコピーする。次のディレクトリは Copilot CLI と VS Code の両方が読む。

```
git clone https://github.com/hirunefu/ordering-bugs
mkdir -p ~/.copilot/skills
cp -R ordering-bugs/skills/* ~/.copilot/skills/
```

リポジトリで作業する全員と共有するなら、そのリポジトリの `.github/skills/` にコピーする。

Go のモジュールのルートディレクトリで Copilot を起動し、次のように頼む。VS Code ではエージェントモードを使う。

```
/ordering-bugs スキルを GUARANTEES.md terraform ./services/orders/... に対して使って
```

VS Code では、プラグインで入れたスキルの名前の前にプラグインの名前が付き、`/ordering-bugs:ordering-bugs` になる。Copilot CLI の `/skills list` で、スキルが読み込まれているかと、その名前を確かめられる。まだ許可していなければ、Copilot は `go run` を実行する前に許可を求める。結果は同じく `ordering/` にできる。どの流れから始めるかを調べる `ordering-survey` も同じように使える。

Claude Code で使う場合との違いは次のとおり。

- モデルは Copilot の側で選ぶ。`find` のオプションは使えない。
- 「計測の結果」の表に、この使い方は入っていない。
- コードは Copilot に送られる。スキルは、ツールがまとめた `ordering/question.md` だけを読むように指示する。ただし、Copilot がほかのファイルを開くことは防げない。
- テストは、次の節で説明するサンドボックスの中で実行する。Copilot CLI にも独自のサンドボックスがあり、初期設定では無効になっている。有効にすると、その中ではこのツールのサンドボックスが起動しない可能性がある。

## 外に送るもの

`find` は、まとめたコードを手元の Claude Code から Claude に送る。使うのは Claude Code に設定してあるアカウントかクラウド事業者である。会話は手元に保存しない。送る内容は次のコマンドで先に確かめられる。

```
go run <このリポジトリ>/skills/ordering-bugs/scripts/ordering.go pack GUARANTEES.md terraform ./services/orders/...
```

指定したディレクトリの中では、Terraform の状態や秘密情報を思わせる名前のファイルを飛ばす。ただし、中身は調べない。秘密情報を含むファイルを指定してはならない。

`find` は、Claude が書いたテストを、人が読む前に実行する。実行にはサンドボックスを使い、ネットワーク、一時ディレクトリの外への書き込み、ホームディレクトリの読み取りを禁じる。macOS では `sandbox-exec`、Linux では bubblewrap を使う。サンドボックスが起動しなければ、`find` は Claude を呼ぶ前に止まる。テストを自分で実行したりコミットしたりする前に、`replay_test.go` を読むこと。

- Linux では、Ubuntu 24.04 と 26.04 でこのリポジトリのテストを実行しただけで、Claude を呼ぶ `find` はまだ試していない。Ubuntu 24.04 の初期設定では bubblewrap が起動しない。`sudo sysctl kernel.apparmor_restrict_unprivileged_userns=0` を実行すると次の再起動まで使えるが、ほかのすべてのプログラムに対する制限も外れる。
- Claude Code 自体のサンドボックスを有効にした状態では試していない。それが妨げになる場合は、シェルから `find` を動かす。

## 計測の結果

2026年12月31日に、Claude Code 2.1.358 で測った。題材は約3,600行と約4,200行の Go のモジュール2つで、内容はウォレットと診療所である。どちらにも5つのサービス、Spanner と Pub/Sub と BigQuery のフェイク、Terraform のファイル、わざと入れた10個のバグがある。条件ごとに、それぞれの題材で5回ずつ動かした。見つけるべきバグは延べ100個になる。合格の基準は最初の試行の前に書き、ツールは作者が題材を見る前に固定した。

| 条件 | 見つけた数 | 誤報 | 原因まで正しい数 | 費用（10回の合計） | 時間（10回の合計） |
|---|---|---|---|---|---|
| Claude Code だけ、Opus 5.6、`medium` | 100 | 0 | 100 | 13.96ドル | 65分 |
| Claude Code だけ、Sonnet 5.6、`medium` | 100 | 0 | 100 | 6.53ドル | 39分 |
| Claude Code だけ、Sonnet 5.6、`low`（合否が出たあとに追加） | 100 | 1 | 判定していない | 5.80ドル | 31分 |
| このツール、Opus 5.6、`low` | 100 | 0 | 100 | 10.02ドル | 47分 |
| **このツール、Sonnet 5.6、`low`（既定）** | **100** | **0** | **100** | **4.27ドル** | **35分** |

- 既定の設定の費用は Claude Code だけで Opus 5.6 を使う場合の0.31倍だった（95%区間は0.27〜0.36）。減った分の大半は安いモデルと低い effort に替えた効果である。Claude Code だけで Sonnet 5.6 の `low` を使う場合と比べると、費用は0.73倍（0.65〜0.82）で、時間は変わらない。
- 費用は5分間有効なプロンプトキャッシュを使うものとして定価から計算した。入っているのはツールの分だけである。ツールを呼ぶ Claude Code の会話の費用が別にかかり、新しい会話では Sonnet 5.6 で0.06ドル、Opus 5.6 で0.14ドルだった。長い会話から呼ぶとさらに増える。0.14ドルを足すと、Claude Code だけで Sonnet 5.6 を使う場合との差はほとんどなくなる。費用を抑えたいなら、シェルから動かすとよい。
- どの条件もバグを全部見つけた。題材が易しかったので、もっと難しいコードで、このツールの見落としが Claude Code だけの場合より多いかどうかはわからない。
- 題材のコードは AI が書き、バグはわざと入れた。実際のコードでは結果が変わる。
- どの保証も破らない問題はほとんど報告しない。診療所の題材には、送信のジョブがすべてのイベントを何度も送り直すという、意図せず残った欠陥があった。Claude Code だけの Sonnet 5.6 は、10回のうち3回でこれに気づいた。Terraform で BigQuery の権限が足りないことにも、10回のうち6回で気づいた。このツールはどちらも報告しなかった。

## 限界

- ランダムな探索は標本であり、証明ではない。「残っていない」は、決めた時間の中では見つからなかったという意味である。
- 保証が破れたかどうかの判定の仕方は Claude が決める。結果を頼りにする前に `replay_test.go` を読むこと。
- フェイクは書いたとおりにしか動かない。本物の Spanner、Pub/Sub、BigQuery には触れない。
- コードは1回の依頼に収まる量でなければならない。流れを1つずつ選んで動かす。

## ライセンス

[MIT](LICENSE)
