import { Header } from "../ui/Header";
import { ErrorMessage, Loading, Refusal } from "../repository/components/common";
import type { ReactNode } from "react";
import { Button, Group, Stack, Switch, Text, TextInput } from "@mantine/core";
import { Play } from "lucide-react";
import { useTranslation } from "react-i18next";

import type {
  CommandFileDetail,
  CommandFileExecutionStatus,
  TraceRecord,
  TraceSummary,
  TeamSummary,
} from "../api/client";
import { CommandRunDetails } from "../App";
import { MemberSelector } from "../MemberSelector";
import { useServerPathHint } from "../serverMachine";
import { CommandInput } from "./CommandInput";
import { blockingMessageKey, hasMissingRequiredArgument } from "./commandEditorState";
import { UnmetRequirements } from "./UnmetRequirements";

type ActiveMember = TeamSummary["members"][number];

export type CommandRunPanelProps = {
  file: CommandFileDetail;
  members: ActiveMember[];
  /** Explicitly selected member; null runs as the team default. */
  person: string | null;
  /** Member the backend runs as when none is selected. */
  defaultPerson: ActiveMember | null;
  onPersonChange: (person: string | null) => void;
  argValues: Record<string, string>;
  onArgValueChange: (name: string, value: string) => void;
  extraArgs: string;
  onExtraArgsChange: (value: string) => void;
  message: string;
  onUpload?: (id: string, path: string) => void;
  onMessageChange: (value: string) => void;
  cwd: string;
  onCwdChange: (value: string) => void;
  workspaceCwd: string;
  showAdvanced: boolean;
  onToggleAdvanced: (value: boolean) => void;
  executionStatus: CommandFileExecutionStatus | null;
  executionStatusError: Error | null;
  checkingStatus: boolean;
  runBusy: boolean;
  locked: boolean;
  saveFeedback: ReactNode;
  onSaveAndRun: () => void;
  /** The selected command’s active run, or its latest result. */
  runTraceId: string | null;
  runSummary: TraceSummary | null;
  /** Why the last run request failed without naming a trace to show. */
  runError: string | null;
  traceError: Error | null;
  displayMember: ActiveMember | undefined;
  traceRecords: TraceRecord[];
  traceLoading: boolean;
  transcriptAvailable?: boolean;
  activeTab: string | null;
  onTabChange: (value: string | null) => void;
};

export function CommandRunPanel(props: CommandRunPanelProps) {
  const { t } = useTranslation();
  const serverPathHint = useServerPathHint();
  const { file, members, executionStatus } = props;

  const { inputs, arguments: args } = file;
  const showDefinedArgs = inputs.defined_args === "auto" && args.length > 0;
  const showExtraArgs = inputs.extra_args === "optional";
  const showMessage = inputs.message !== "hidden";
  const messageRequired = inputs.message === "required";
  const missingRequiredArgument = hasMissingRequiredArgument(args, inputs, props.argValues);

  const blockingCode = executionStatus?.blocking_code ?? null;
  const unsatisfied = (executionStatus?.requirements ?? []).filter((req) => !req.satisfied);
  const runner = members.find((member) => member.person_id === props.person) ?? props.defaultPerson;
  const blockingReason = blockingCode
    ? t(blockingMessageKey(blockingCode, executionStatus?.blocking_context ?? {}))
    : !runner
      ? t("commands.noMembersBody")
      : missingRequiredArgument
        ? t("commands.requiredArguments")
        : messageRequired && !props.message.trim()
          ? t("commands.requiredMessage")
          : null;

  return (
    <section className="command-run-panel" aria-label={t("commands.verifyHeading")}>
      <Header order={4} grow title={t("commands.verifyHeading")} />
      <div className="command-run-columns">
        <Stack className="command-run-settings" gap="sm">
          <Stack className="command-run-inputs" gap="sm">
            <Group>
              <MemberSelector
                ariaLabel={t("commands.runner", { member: runner?.name ?? "" })}
                label={t("commands.runnerLabel")}
                showName
                member={runner}
                members={members}
                onChange={props.onPersonChange}
              />
            </Group>
            {showDefinedArgs ? (
              <div className="command-args-grid">
                {args.map((argument) => (
                  <TextInput
                    key={`${argument.kind}-${argument.name}`}
                    label={argument.name}
                    required={argument.required}
                    placeholder={argument.default || t(`commands.argumentKind.${argument.kind}`)}
                    value={props.argValues[argument.name] ?? ""}
                    onChange={(event) =>
                      props.onArgValueChange(argument.name, event.currentTarget.value)
                    }
                  />
                ))}
              </div>
            ) : null}

            {showExtraArgs ? (
              <TextInput
                label={t("commands.extraArgs")}
                placeholder={t("commands.extraArgsPlaceholder")}
                value={props.extraArgs}
                onChange={(event) => props.onExtraArgsChange(event.currentTarget.value)}
              />
            ) : null}

            {showMessage ? (
              <CommandInput
                required={messageRequired}
                label={t("commands.message")}
                description={t("commands.messageDescription")}
                rows={3}
                resize="vertical"
                value={props.message}
                onChange={props.onMessageChange}
                onUpload={props.onUpload}
              />
            ) : null}

            {/* The toggle stays directly above what it reveals. */}
            <Switch
              checked={props.showAdvanced}
              label={t("commands.advanced")}
              onChange={(event) => props.onToggleAdvanced(event.currentTarget.checked)}
            />
            {props.showAdvanced ? (
              <TextInput
                label={t("commands.cwd")}
                description={`${serverPathHint} ${t("commands.cwdDescription", { cwd: props.workspaceCwd })}`}
                value={props.cwd}
                onChange={(event) => props.onCwdChange(event.currentTarget.value)}
              />
            ) : null}
          </Stack>

          <Stack className="command-run-actions" gap="sm">
            <Group gap="sm" align="flex-start">
              <Button
                leftSection={<Play size={16} />}
                loading={props.runBusy}
                disabled={
                  props.locked ||
                  props.checkingStatus ||
                  Boolean(blockingReason || props.executionStatusError)
                }
                onClick={props.onSaveAndRun}
              >
                {t("commands.saveAndRun")}
              </Button>
              {props.checkingStatus && !executionStatus ? <Loading /> : null}
            </Group>
            {props.saveFeedback ??
              (props.runError ? (
                <Refusal>
                  <div>{t("commands.runFailed")}</div>
                  <div>{props.runError}</div>
                </Refusal>
              ) : props.executionStatusError ? (
                <ErrorMessage error={props.executionStatusError} />
              ) : blockingReason ? (
                <Refusal>
                  <Stack gap="sm">
                    <Text size="sm">{t("commands.runBlockedTitle")}</Text>
                    <Text size="sm">{blockingReason}</Text>
                    {blockingCode && unsatisfied.length > 0 ? (
                      <UnmetRequirements requirements={unsatisfied} size="sm" />
                    ) : null}
                  </Stack>
                </Refusal>
              ) : null)}
          </Stack>
        </Stack>

        <div className="command-run-output">
          {props.traceError ? <ErrorMessage error={props.traceError} /> : null}
          {props.runSummary ? (
            <CommandRunDetails
              key={props.runSummary.trace_id}
              summary={props.runSummary}
              member={props.displayMember}
              records={props.traceRecords}
              loading={props.traceLoading}
              transcriptAvailable={props.transcriptAvailable}
              activeTab={props.activeTab}
              onTabChange={props.onTabChange}
            />
          ) : props.traceError ? null : props.traceLoading || props.runTraceId ? (
            <Loading />
          ) : (
            <div className="empty-row">{t("commands.noRunsYet")}</div>
          )}
        </div>
      </div>
    </section>
  );
}
