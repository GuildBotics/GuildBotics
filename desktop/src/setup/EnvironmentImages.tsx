import {
  Button,
  Code,
  CopyButton,
  Group,
  Modal,
  Radio,
  Stack,
  Text,
  TextInput,
} from "@mantine/core";
import { Check, Copy, Plus } from "lucide-react";
import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { isApiError, type EnvironmentImageStatus } from "../api/client";
import * as api from "../repository/api/endpoints";
import type {
  CachedImage,
  CiSettings as Settings,
  ImageOperation,
  MissingImage,
} from "../repository/api/types";
import {
  DiagnosticOutput,
  ErrorMessage,
  Loading,
  Notice,
  Refusal,
  StateBadge,
  Time,
} from "../repository/components/common";
import { useT, type MessageKey } from "../repository/i18n";
import { useCiChange, useCiSettings } from "../repository/query/hooks";
import { formatBinarySize } from "../ui/binarySize";
import { InfoCallout } from "../ui/formParts";
import { ActivityIndicator } from "../ui/ActivityIndicator";
import { Header } from "../ui/Header";
import { EnvironmentCommand } from "./EnvironmentCommand";

/** A digest cut in the middle: `sha256:` and its first 8 hex digits, then the last 9 characters. */
function shorten(digest: string): string {
  return digest.length > 24 ? `${digest.slice(0, 15)}…${digest.slice(-9)}` : digest;
}

export function EnvironmentImages({
  manageImages,
  workspace,
}: {
  manageImages: boolean;
  workspace: string | null;
}) {
  const repoT = useT();
  const settings = useCiSettings(manageImages);
  const { images, operation, executor } = (manageImages ? settings.data : undefined) ?? {};
  const client = useQueryClient();
  const imageLoadFinished = operation?.state === "succeeded" ? operation.finished_at : null;
  useEffect(() => {
    if (imageLoadFinished) {
      void client.invalidateQueries({ queryKey: ["agent-environment-images"] });
      void client.invalidateQueries({ queryKey: ["agent-environment-status"] });
    }
  }, [client, imageLoadFinished]);
  const [adding, setAdding] = useState(false);
  const belongsHere = ({ repository }: { repository: string }) =>
    workspace === null || repository.startsWith(`${workspace}/`);
  const missing = (images?.missing ?? [])
    .map((image) => ({ ...image, repositories: image.repositories.filter(belongsHere) }))
    .filter((image) => image.repositories.length > 0);
  const added = new Set(
    operation?.state === "succeeded" ? operation.loaded.map((image) => image.reference) : [],
  );

  return (
    <section aria-label={repoT("ci.settings.images")}>
      <Header
        order={4}
        title={repoT("ci.settings.images")}
        description={manageImages ? repoT("ci.settings.sharedImages") : undefined}
        action={
          manageImages &&
          settings.isSuccess && (
            <Button
              size="xs"
              variant="default"
              style={{ flexShrink: 0 }}
              leftSection={<Plus size={14} />}
              onClick={() => setAdding(true)}
            >
              {repoT("ci.settings.addImage")}
            </Button>
          )
        }
      />
      <Stack gap="md">
        {manageImages && settings.isPending && <Loading />}
        {manageImages && settings.isError && <ErrorMessage error={settings.error} />}
        {executor && (
          <Text size="xs" c="dimmed">
            {repoT("ci.settings.imageCache")} <Code>{executor.home}</Code>
          </Text>
        )}
        {executor && !executor.msb && (
          <Refusal>
            {repoT("ci.settings.msbUnavailable")}
            <DiagnosticOutput detail={executor.problem} />
          </Refusal>
        )}
        {images?.error && <Refusal>{images.error}</Refusal>}
        {operation?.state === "running" && (
          <div role="status">
            <ActivityIndicator
              state="running"
              label={repoT("ci.settings.adding", { target: operation.target })}
            />
          </div>
        )}
        {missing.map((image) => (
          <Missing key={image.image} image={image} />
        ))}
        {images && images.cached.length > 0 ? (
          <div className="list" role="list" aria-label={repoT("ci.settings.cached")}>
            {images.cached.map((image) => (
              <Cached
                key={image.reference}
                image={{ ...image, used_by: image.used_by.filter(belongsHere) }}
                added={added.has(image.reference)}
              />
            ))}
          </div>
        ) : (
          images &&
          !images.error && (
            <div className="list">
              <div className="empty-row">
                {repoT("ci.settings.emptyTitle")}
                <Text size="sm" c="dimmed" mt={4}>
                  {repoT("ci.settings.emptyHelp")}
                </Text>
              </div>
            </div>
          )
        )}
      </Stack>
      {manageImages && (
        <AddImage operation={operation ?? null} opened={adding} onClose={() => setAdding(false)} />
      )}
    </section>
  );
}

/** An image pipelines name that the cache does not hold. */
function Missing({ image: m }: { image: MissingImage }) {
  const repoT = useT();
  const users = m.repositories
    .map((r) => repoT("ci.settings.jobsOf", { jobs: r.jobs.join(", "), repository: r.repository }))
    .join(" · ");
  return (
    <InfoCallout title={repoT("ci.settings.missingTitle", { users })}>
      <Stack gap={4}>
        <code className="secret">{m.image}</code>
        <Text size="sm">{repoT("ci.settings.missingAbsent")}</Text>
      </Stack>
    </InfoCallout>
  );
}

function Cached({ image: c, added }: { image: CachedImage; added: boolean }) {
  const repoT = useT();
  const users = c.used_by.map((u) => `${u.repository} (${u.jobs.join(", ")})`).join(" · ");
  return (
    <div role="listitem" className="setting-row environment-image-row">
      <div className="setting-row-name">
        <Group gap="xs" wrap="nowrap">
          <Text size="sm" title={c.reference} truncate style={{ minWidth: 0 }}>
            {c.reference}
          </Text>
          {added && <StateBadge>{repoT("ci.settings.added")}</StateBadge>}
        </Group>
        <Text size="xs" c="dimmed">
          {formatBinarySize(Math.max(c.size_bytes, 2 ** 20))} · <Time value={c.created_at} date />
          {users && ` · ${repoT("ci.settings.usedBy", { repositories: users })}`}
        </Text>
        <Text size="xs" c="dimmed" className="mono" title={c.digest} truncate>
          {shorten(c.digest)}
        </Text>
      </div>
      <CopyReference value={c.reference} />
    </div>
  );
}

/** Copies an image's tag: the value to write as `image` in `.guildbotics-ci.toml`. */
function CopyReference({ value }: { value: string }) {
  const repoT = useT();
  return (
    <CopyButton value={value} timeout={2000}>
      {({ copied, copy }) => (
        <Button
          size="compact-xs"
          variant="default"
          leftSection={copied ? <Check size={12} /> : <Copy size={12} />}
          onClick={copy}
        >
          {repoT(copied ? "common.copied" : "ci.settings.copyReference")}
        </Button>
      )}
    </CopyButton>
  );
}

type Source = "pull" | "load";

/** Where an image comes from: the one field the dialog asks for, and the operation that adds it. */
const SOURCES: Record<
  Source,
  {
    label: MessageKey;
    field: MessageKey;
    description?: MessageKey;
    placeholder: string;
    add: (value: string) => Promise<Settings>;
  }
> = {
  pull: {
    label: "ci.settings.pull",
    field: "ci.settings.pullReference",
    placeholder: "debian:bookworm",
    add: api.admin.pullImage,
  },
  load: {
    label: "ci.settings.load",
    field: "ci.settings.loadPath",
    description: "ci.settings.loadHelp",
    placeholder: "/path/to/image.tar",
    add: api.admin.loadImage,
  },
};

/** The "Add image" dialog: it starts a pull or a load and follows it (the page polls a running operation) to its outcome. */
function AddImage({
  operation,
  opened,
  onClose,
}: {
  operation: ImageOperation | null;
  opened: boolean;
  onClose: () => void;
}) {
  const repoT = useT();
  const [source, setSource] = useState<Source>("pull");
  const [value, setValue] = useState("");
  // Whether this opening of the dialog started an operation: its outcome stays shown until the dialog closes.
  const [started, setStarted] = useState(false);
  const add = useCiChange((s: { source: Source; value: string }) => SOURCES[s.source].add(s.value));
  const running = operation?.state === "running";
  const shown = operation && (running || started) ? operation : null;
  const { field, description, placeholder } = SOURCES[source];
  function close() {
    setSource("pull");
    setValue("");
    setStarted(false);
    add.reset();
    onClose();
  }
  return (
    <Modal
      opened={opened}
      onClose={close}
      title={repoT("ci.settings.addImage")}
      closeButtonProps={{ "aria-label": repoT("common.close") }}
      centered
    >
      <form
        aria-label={repoT("ci.settings.addImage")}
        onSubmit={(e) => {
          e.preventDefault();
          add.mutate(
            { source, value: value.trim() },
            {
              onSuccess: () => {
                setStarted(true);
                setValue("");
              },
            },
          );
        }}
      >
        <Stack gap="md">
          <Radio.Group
            label={repoT("ci.settings.source")}
            value={source}
            onChange={(v) => setSource(v as Source)}
          >
            <Stack gap="xs" mt={6}>
              {(["pull", "load"] as const).map((s) => (
                <Radio key={s} value={s} label={repoT(SOURCES[s].label)} />
              ))}
            </Stack>
          </Radio.Group>
          <TextInput
            label={repoT(field)}
            description={description && repoT(description)}
            placeholder={placeholder}
            value={value}
            onChange={(e) => setValue(e.currentTarget.value)}
            data-autofocus
          />
          {shown && <Outcome operation={shown} />}
          {add.isError &&
            (isApiError(add.error, "conflict") ? (
              <Refusal>{repoT("ci.settings.busy")}</Refusal>
            ) : (
              <ErrorMessage error={add.error} />
            ))}
          <Group justify="flex-end">
            <Button
              variant="filled"
              type="submit"
              disabled={running || add.isPending || !value.trim()}
            >
              {repoT("ci.settings.addSubmit")}
            </Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  );
}

/** What the operation is doing, or what it brought or why it failed. */
function Outcome({ operation: op }: { operation: ImageOperation }) {
  const repoT = useT();
  if (op.state === "running") {
    return (
      <div role="status">
        <ActivityIndicator
          state="running"
          label={repoT("ci.settings.adding", { target: op.target })}
        />
      </div>
    );
  }
  if (op.state === "failed") return op.detail ? <Refusal>{op.detail}</Refusal> : null;
  return (
    <Stack gap={6} role="list" aria-label={repoT("ci.settings.loaded")}>
      {op.loaded.map((l) => (
        <div key={l.reference} role="listitem" className="setting-row">
          <span className="setting-row-name">
            <Notice>{repoT("ci.settings.addedImage", { reference: l.reference })}</Notice>
          </span>
          <CopyReference value={l.reference} />
        </div>
      ))}
    </Stack>
  );
}

/** The declared base image on this device, with the command that loads it. */
export function BaseImageStatus({ image }: { image: EnvironmentImageStatus }) {
  const { t } = useTranslation();
  if (!image.reference) {
    return (
      <Group gap="xs">
        <StateBadge>{t("setup.intelligence.environment.imageDefault")}</StateBadge>
        <Text size="xs" c="dimmed" ff="monospace">
          {image.default}
        </Text>
      </Group>
    );
  }
  // Nothing loaded is a problem; loaded but not what is declared is a
  // warning, the turns run on it; loaded and declared is fine.
  const state = !image.held
    ? "imageMissing"
    : image.present
      ? "imagePresent"
      : image.digest
        ? "imageDiffers"
        : "imageUndeclared";
  return (
    <Stack gap="xs" py={4}>
      <Group gap="xs">
        <StateBadge
          tone={
            state === "imagePresent" ? "neutral" : state === "imageMissing" ? "danger" : "warning"
          }
        >
          {t(`setup.intelligence.environment.${state}`)}
        </StateBadge>
        <Text size="xs" c="dimmed" ff="monospace">
          {`${image.reference} `}
          {image.architecture}
          {image.held ? ` ${image.held.slice(0, "sha256:".length + 12)}` : ""}
        </Text>
      </Group>
      <Text size="xs" c="dimmed">
        {t("setup.intelligence.environment.imageDeclaredFor", {
          architectures: Object.keys(image.digests).sort().join(", "),
        })}
      </Text>
      {image.problem ? <Text size="sm">{image.problem}</Text> : null}
      {image.warning ? <Text size="sm">{image.warning}</Text> : null}
      {image.present ? null : (
        <>
          <Text size="xs" c="dimmed">
            {t("setup.intelligence.environment.imageLoadHint")}
          </Text>
          <EnvironmentCommand command={image.load_command} />
        </>
      )}
    </Stack>
  );
}
