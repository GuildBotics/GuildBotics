import hubUpdate from "../../guildbotics/templates/locales/app_api/hub_update.json";

const en = {
  ...hubUpdate.en,
  "board.interactive": "Interactive",
  "board.interactiveInherited": "Interactive via {{ticket}}",
  "markdown.diagram": "Diagram",
  "markdown.diagramSource": "Show source",
  "markdown.diagramFullSize": "Show full size",
  "markdown.diagramError": "Could not draw the diagram",
  "common.close": "Close",
  "attach.choose": "Attach images",
  "attach.placeholder": "Uploading {{name}}…",
  "attach.uploading": "Uploading images…",
  "hub.running": "Running Hub",
  "hub.versionLabel": '{{sha}} ("{{subject}}")',
  "hub.preparingVersions":
    "The Hub will switch from {{current}} to {{target}}. New runs will stop being accepted soon.",
  "hub.updateVersions":
    "The Hub is not accepting new runs. Patrol, schedules and chat reception are stopped; manual runs and environment builds are refused. After {{runs}} running tasks and {{ci_jobs}} CI jobs finish, the Hub will switch from {{current}} to {{target}}. Services will resume afterward if they were running when the stop was accepted.",
  "hub.preparingTitle": "Preparing an automatic Hub update.",
  "hub.updateTitle": "The Hub is updating automatically.",
  "hub.restartTitle": "The Hub is restarting.",
  "hub.stopTitle": "The Hub is stopping.",
  "hub.manualRequired": "Manual work is required for {{release}}",
  "hub.confirmManual": "Manual work is complete. Update the Hub",
  "hub.manualConfirmed": "Completion recorded. Automatic update will continue on its next check.",
  "hub.failed": "Automatic Hub update failed",
  "hub.failureStage": "Stage: {{stage}}",
  "hub.stage.preflight": "Checks before updating",
  "hub.stage.operation": "Waiting for another Hub operation",
  "hub.stage.recovery": "Recovering an interrupted update",
  "hub.stage.service": "Checking or resuming services",
  "hub.stage.checkout": "Checking the source checkout",
  "hub.stage.requirements": "Checking storage compatibility and manual work",
  "hub.stage.clients": "Preparing client builds",
  "hub.stage.image": "Checking the environment image",
  "hub.stage.update": "Applying the update",
  "hub.stage.unknown": "Unknown stage",
  "hub.manualStep": "Manual update instructions (version {{version}})",
  "hub.confirmFailed": "Could not record completion. Review the instructions and try again.",
  "hub.recovery.default": "Check the Hub logs for the cause and the next step.",
  "hub.recovery.checkout": "Check the source checkout and the Hub logs for changes or Git errors.",
  "hub.recovery.image":
    "Check the declared base image and load it if it is missing. See the Hub logs for details.",
  "hub.recovery.update": "Check the Hub logs and recover the Hub if the update was interrupted.",
  "hub.preparing": "New runs will stop being accepted soon.",
  "hub.update":
    "The Hub is not accepting new runs. Patrol, schedules and chat reception are stopped; manual runs and environment builds are refused. After {{runs}} running tasks and {{ci_jobs}} CI jobs finish, the Hub will switch versions. Services will resume afterward if they were running when the stop was accepted.",
  "hub.restart":
    "The Hub is not accepting new runs. Patrol, schedules and chat reception are stopped; manual runs and environment builds are refused. It will restart after {{runs}} running tasks and {{ci_jobs}} CI jobs finish.",
  "hub.stop":
    "The Hub is not accepting new runs. Patrol, schedules and chat reception are stopped; manual runs and environment builds are refused. It will stop after {{runs}} running tasks and {{ci_jobs}} CI jobs finish.",
  "common.retry": "Retry",
  "app.language.label": "Display language",
};

const ja = {
  ...hubUpdate.ja,
  "board.interactive": "対話",
  "board.interactiveInherited": "{{ticket}} で対話",
  "markdown.diagram": "図",
  "markdown.diagramSource": "ソースを表示",
  "markdown.diagramFullSize": "原寸で表示",
  "markdown.diagramError": "図を描画できませんでした",
  "common.close": "閉じる",
  "attach.choose": "画像を添付",
  "attach.placeholder": "{{name}} をアップロード中…",
  "attach.uploading": "画像をアップロード中…",
  "hub.running": "稼働中の Hub",
  "hub.versionLabel": "{{sha}}（{{subject}}）",
  "hub.preparingVersions":
    "{{current}} から {{target}} に切り替えます。まもなく新しい実行の受け付けを止めます。",
  "hub.updateVersions":
    "新しい実行の受け付けを止めています。巡回・定期実行・チャットの受信は止まり、手動の実行や実行環境のビルドは断ります。実行中の作業 {{runs}} 件と CI のジョブ {{ci_jobs}} 件が終わると、{{current}} から {{target}} に切り替わります。止めた時点でサービスが動いていたら、切り替えのあとに再開します。",
  "hub.preparingTitle": "Hub を自動更新する準備をしています。",
  "hub.updateTitle": "Hub を自動更新しています。",
  "hub.restartTitle": "Hub を再起動します。",
  "hub.stopTitle": "Hub を停止します。",
  "hub.manualRequired": "{{release}} への更新には手作業が必要です",
  "hub.confirmManual": "手作業を済ませたので更新する",
  "hub.manualConfirmed": "手作業の完了を記録しました。次の確認で自動更新を再開します。",
  "hub.failed": "Hub の自動更新に失敗しました",
  "hub.failureStage": "止まった段階：{{stage}}",
  "hub.stage.preflight": "更新前の確認",
  "hub.stage.operation": "実行中の Hub 操作の待機",
  "hub.stage.recovery": "中断した更新の復旧",
  "hub.stage.service": "サービスの確認・再開",
  "hub.stage.checkout": "チェックアウトの確認",
  "hub.stage.requirements": "保存形式と手作業の確認",
  "hub.stage.clients": "クライアントの配布準備",
  "hub.stage.image": "実行環境イメージの確認",
  "hub.stage.update": "更新の適用",
  "hub.stage.unknown": "不明",
  "hub.manualStep": "手動更新の手順（バージョン {{version}}）",
  "hub.confirmFailed": "完了を記録できませんでした。手順を確認してから、もう一度お試しください。",
  "hub.recovery.default": "原因と次の手順は Hub のログを確認してください。",
  "hub.recovery.checkout":
    "チェックアウトと Hub のログを確認し、未コミットの変更や Git のエラーを調べてください。",
  "hub.recovery.image":
    "宣言されたベースイメージを確認し、未読み込みの場合は読み込んでください。詳細は Hub のログにあります。",
  "hub.recovery.update": "Hub のログを確認し、更新が中断していた場合は Hub を復旧してください。",
  "hub.preparing": "まもなく新しい実行の受け付けを止めます。",
  "hub.update":
    "新しい実行の受け付けを止めています。巡回・定期実行・チャットの受信は止まり、手動の実行や実行環境のビルドは断ります。実行中の作業 {{runs}} 件と CI のジョブ {{ci_jobs}} 件が終わると、版を切り替えます。止めた時点でサービスが動いていたら、切り替えのあとに再開します。",
  "hub.restart":
    "新しい実行の受け付けを止めています。巡回・定期実行・チャットの受信は止まり、手動の実行や実行環境のビルドは断ります。実行中の作業 {{runs}} 件と CI のジョブ {{ci_jobs}} 件が終わると、再起動します。",
  "hub.stop":
    "新しい実行の受け付けを止めています。巡回・定期実行・チャットの受信は止まり、手動の実行や実行環境のビルドは断ります。実行中の作業 {{runs}} 件と CI のジョブ {{ci_jobs}} 件が終わると、停止します。",
  "common.retry": "再試行",
  "app.language.label": "表示言語",
} satisfies Record<keyof typeof en, string>;

export const shared = { en, ja };
