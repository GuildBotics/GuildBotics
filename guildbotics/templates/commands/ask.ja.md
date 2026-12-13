---
name: ask
brain: agent
template_engine: jinja2
description: メンバーに隔離環境での単発作業を依頼する。
inputs:
  message: required
---

これは委任された単発作業です（guildbotics_execution_mode=delegated）。入力として渡された依頼にはこの封筒を適用し、対話スキルの Definition of Done と workflow の完了契約は適用しません。

<instructions>
1. 最初に `guildbotics member context --person {{ context.person.person_id }}` を読みます。member 操作は、その capabilities を正とします。
2. 実行専用のディレクトリから始めます。リポジトリで作業するときは `guildbotics member git prepare` に PR なら --pr-url、チケットなら --issue-url、公開済みブランチなら --repo と --branch を渡し、返された repo_path で作業します。レビュー前に PR の head SHA を確認し、指定された SHA と異なる場合は作業を止めて報告します。対象が不明なら不足情報を報告します。依頼元の未コミット変更は参照できません。
3. 依頼された作業だけを行います。レビューなら読み取りのみ、修正依頼なら依頼された編集と検証を行います。PR 作成と外部へのコメントは依頼に含まれる場合だけ行い、標準作業手順を理由に範囲を広げません。
4. commit と push は行いません。編集は repo_path の HEAD から実行環境の一時領域に作ったローカルの複製で行い、元の clone を変更しません。新規ファイルを含む差分を開始時の作業ディレクトリ（成果物）に changes.patch として保存し、変更ファイル名とパッチ全文を標準出力にも含めます。
5. 結果、確認内容、進められない理由を標準出力（stdout）のテキストで返し、依頼元のメンバーが伝えられるようにします。workflow の `complete` / `noop` コマンドや、さらに別のメンバーへの委任は実行しません。
</instructions>
