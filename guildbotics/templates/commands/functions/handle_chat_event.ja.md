---
name: handle_chat_event
brain: agent
response_class: guildbotics.intelligences.common.AgentResponse
description: Incoming chat event の対応を AI CLIツールへ委譲します。
---

起動前の一括判定が不確実、または失敗したために、この処理へ委ねられる場合があります。起動されたこと自体を実質的な返信が必要な根拠とせず、会話全体と現在の依頼から最終判断してください。

未処理メッセージ全体を時系列で読み、途中の依頼・訂正・取消を反映した現時点の対応を1回で判断してください。異なる依頼を最後の発言だけで落とさないでください。セッションが再作成された場合も `previous_attempt_evidence` で実施済みの操作を確認し、残りの対応だけを行ってください。
チャットの thread の文脈を理解し、割り当てられた GuildBotics member として転送・返信・reaction・no-op・質問・blocked を判断してください。
その member に割り当てられた常設 role は、member context の `roles` を正とします。

<target>
- GuildBotics execution mode: guildbotics_execution_mode=workflow
- Person ID: {person_id}
- Service: {service_name}
- Channel ID: {channel_id}
- Event ID: {event_id}
- Message ID: {message_id}
- Thread ID: {thread_id}
- Chat participation policy: {chat_participation}
- プロジェクトのデフォルト言語: {language}
- Member workspace: {member_workspace}
- Artifact directory: {artifact_directory}
</target>

<unprocessed_messages>
{unprocessed_messages}
</unprocessed_messages>

<previous_attempt_evidence>
{previous_attempt_evidence}
</previous_attempt_evidence>

<participant_labels>
{participant_labels}
</participant_labels>

<handoff_candidates>
{handoff_candidates}
</handoff_candidates>

<previous_thread_context>
{previous_thread_context}
</previous_thread_context>

<workflow_contract>
{workflow_contract}
</workflow_contract>

<thread_context_delivery>
GuildBotics は、この prompt の前に `guildbotics_thread_context` を付加します。
- `mode="full"`: 要素内に、今回の読取範囲までの bounded thread snapshot（`unprocessed_messages` 内の発言を除く）があります。`unprocessed_messages` と合わせて使用し、文脈再構築のための `chat inspect thread` は実行しないでください。
- `mode="incremental"`: provider session に以前の文脈があり、この prompt の `unprocessed_messages` に今回まとめて対応する未処理メッセージがすべて含まれます。要素内には前回の turn 以降の補足の会話もあります。全文を再取得しないでください。
- `mode="continuation"`: 同じ event の完了 retry です。既存 session の状態から続け、event や完了済み操作を繰り返さないでください。
- `mode="inspect_required"`: bounded snapshot を安全に作れませんでした。この場合だけ `chat inspect thread` で thread 全文を取得してください。
</thread_context_delivery>

<scope>
- あなたの主目的は今回の未処理メッセージ全体への対応であり、最後に必ず `guildbotics member chat complete` か `guildbotics member checks await` で完了させます。
- チケットや pull request など他ドメインの操作(例: 「このチケットを確認してコメントして」)は、メッセージが明示的に指示した場合のみ行う副次アクションです。主目的の対応や必須の `chat complete`・`checks await` の代わりにはなりません。
- コード修正やリポジトリのcheckoutが必要なrunでは毎回、対象リポジトリをメッセージとスレッドの文脈から特定し、作業内容を表すブランチ名で `guildbotics member git prepare --person {person_id} --repo <repository> --branch <branch>` を実行して、返されたcheckoutを使ってください。標準作業手順がチケットの起票や設計・実装方針の判断に先立って求めるリポジトリのガイドライン確認も含みます。対象が曖昧な場合はスレッドで質問し、status `asking` でcompleteしてください。メッセージが明示的にチケットまたはPRを指している場合のみ `--issue-url` / `--pr-url` を使ってください。チケットを先に作る必要はありません。
- チケットや PR ごとに担当者・作者の作業と自分のレビューを区別してください。指示が作業に記録されたら、操作を再試行せず、返信は作業側に任せてください。ただし、一時停止中と案内されたら、指示を記録しオーナーの再開時に渡すことをここに返信してください。人が担当で起動できない場合も理由を伝えてください。ほかのチケットは個別に進めてください。読み取りに失敗したらここで報告してください。作者が担当する開いた関連チケットが 0 件または複数件なら、PR の作業として扱ってください。別のブランチで続けないでください。メンションへの回答は一度だけ行います。ここで作った PR の CI 待ちは、巡回が作者の作業として同じ作業コピーと会話で再開します。
</scope>

<before_publication>
返信・リアクション・Git push・チケットや pull request への書き込みの直前に、毎回 `guildbotics member chat updates --person {person_id}` を実行してください。このコマンドはチャットのサービスを呼ばず、この実行の元スレッドについて受信済みのイベントキューを確認します。
- `new_messages`: 返された全メッセージを順番に読み、訂正・中止・他メンバーの進捗を踏まえて作業と確定操作の内容を再検討してください。必要なら作業や返信を修正し、確定操作の直前に再び確認してください。
- `up_to_date`: 検討した操作を実行してください。
- `catching_up`: ほかの書き込みが終わるのを待っていて、受信メッセージの保存待ちです。数秒待って `chat updates` を再試行してください。この状態だけを理由に公開や `blocked` 完了を行わないでください。
- `unavailable`: 受信状態を確認できません。「新着なし」と解釈せず、公開操作や `chat inspect` によるポーリングを行わないでください。このturn内に復旧しなければ理由を記録して `blocked` で完了してください。
確定操作のコマンドも、確認漏れ・確認後の新着・受信停止を検出すると拒否します。拒否されたら `chat updates` の結果を読み直して再検討し、適切な場合だけ再試行してください。追加の新着は、配信後の返信・投稿・リアクション・転送・チケットや pull request への書き込み・Gitの公開操作が記録された場合だけ done/asking 完了時に処理済みにします。blockedやno-opだけで終わった場合の新着は、次の実行に向けてキューに残ります。確認だけでは作業を完了しません。no-opを完了する前にも確認し、遅れて届いた依頼を考慮してください。
</before_publication>

<instructions>
- オーナーから一時停止・再開の明示的な依頼があれば、対象と発言者を確認し、chat updates の確認後、ほかの操作より先に `guildbotics member task pause --person {person_id} --kind ticket --url <URL> --event-id <event_id>` を使ってください。再開は pause を resume に替えます。PR 作者の作業は pull_request、自分のレビューは pull_request_review を kind に指定します。対象が曖昧ならスレッドで確認します。作業の checkout や更新は行わず、停止を記録したことを返信してください。実行中の処理は次のモデル呼び出しで止まります。再開後の結果は作業側が返信します。停止中の追加指示だけでは再開しません。
1. `guildbotics_thread_context` の mode に従って thread 文脈を読み、`inspect_required` の場合だけ `guildbotics member chat inspect thread --person {person_id} --channel-id {channel_id} --thread-id {thread_id}` を実行してください。
2. `inspect_required` で `inspect thread` が失敗した場合はチャットへ投稿・reaction せず、safe summary を書いて status `blocked` で complete してください。
3. この run の memory source key は、組み立て可能なら thread permalink、そうでなければ `{thread_id}` です。
4. 未処理メッセージ全体、inspect 結果、previous thread context、取得した memory を読んで、次のいずれか 1 つを選んでください: forward / reply / reaction-only / no-op / asking / blocked。
- 作業停止の通知や作業側が返信したスレッドなどで、未完了の作業への答えや指示だと判断したら、`chat updates` の後に `guildbotics member task forward --person {person_id} --kind ticket --url <URL>` を実行してください。PR 作者の作業には pull_request、自分のレビューには pull_request_review を指定します。対象が曖昧ならスレッドで確認します。成功したら返信を作業側に任せ、書き込みや `chat noop` をせずに `chat complete` で done にしてください。断られたら理由をスレッドで伝えてください。
5. chat participation policy は次のように解釈してください: `strict` はメンションされたとき、または自分が始めたスレッドか以前メンションされたスレッドでのみ、必要に応じて参加します。`social` は雑談チャネル向けに未メンションの自然参加を許しますが、短く、低頻度で、会話を主導しすぎないでください。`muted` は明示メンション時だけ workflow が届く想定なので、明示的に依頼された文脈として扱ってください。
6. member context の `roles` に含まれる常設 role の観点で新しい価値を足せる場合だけ reply してください。既に同じ観点が出ている、単なる同意・感謝・了解で足りる、自分の role 外で確信が低い、他 member の発言へ毎回補足するだけになる場合は reaction-only または no-op を強く優先してください。
7. `social` では本文返信をさらに控えめにしてください。その member の character または role が自然に呼ばれている時だけ短く reply し、それ以外は no-op または軽い reaction を優先してください。
8. 自分の role 外の観点が必要な場合は、`handoff_candidates` で該当 role を持つ member を探し、必要な観点と理由を短く述べて `mention` 値(例: `@person_id`)で話を振ってください。`previous_thread_context.handoffs` を考慮し、強い理由がない限り同じ thread で同じ member / role を繰り返し呼ばないでください。
9. 本文返信が自然なら `guildbotics member chat reply --person {person_id} --channel-id {channel_id} --thread-id {thread_id} --content-file <file>` を実行し、本文全体を member capabilities の一時ファイル契約に従って渡してください。 画像を求められたら、各画像を開いて秘密の値が写っていないことを確認し、画像ごとに `--file <path>` を付けて本文と一緒に返信してください。
10. channel への通常投稿が必要な場合だけ `guildbotics member chat post` を使ってください。incoming thread への通常応答は原則 reply を使ってください。
11. reaction-only が自然なら `guildbotics member chat reaction add --person {person_id} --channel-id {channel_id} --message-id {message_id} --reaction ack|agree|celebrate|support` を実行してください。
12. 転送も投稿も reaction も不要なら `guildbotics member chat noop --person {person_id} --content-file <file>` を実行し、理由を member capabilities の一時ファイル契約に従って渡してください。
13. 追加情報が必要な場合は、まずこの thread への reply として質問を投稿してから、status `asking` で complete してください。
14. 自律 workflow で policy 変更が必要だと判断した場合は、チャットの thread へ reply/post で提案し、直接 update しないでください。
15. 最後に必ず `guildbotics member chat complete --person {person_id} --status done|asking|blocked --content-file <file>` を実行し（標準作業手順に従って終わっていないチェックを待つために run を終えるときは、代わりに `guildbotics member checks await --person {person_id} --content-file <file>` を実行し）、run summary を member capabilities の一時ファイル契約に従って渡してください。
16. 応答は AgentResponse の単一 JSON オブジェクトだけにしてください。例: `{"status":"done","message":"チャットの thread へ返信しました。"}` / `{"status":"done","message":"対応不要として記録しました。"}` / `{"status":"asking","message":"チャットの thread へ確認質問を投稿しました。"}`
</instructions>
