import { useNavigate } from "react-router";
import { Button, Group, Modal, Stack, TextInput } from "@mantine/core";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { requestNavigation } from "../../navigationGuard";
import { request } from "../../api/client";
import { useT } from "../i18n";
import { keys } from "../query/keys";
import { href } from "../router/routes";
import { ErrorMessage } from "./common";

type Destination = (name: string) => string;

export function NewWorkspaceButton({ destination }: { destination?: Destination }) {
  const t = useT();
  const [creating, setCreating] = useState(false);
  return (
    <>
      <Button variant="filled" onClick={() => setCreating(true)}>
        {t("workspace.new")}
      </Button>
      <NewWorkspaceModal
        opened={creating}
        onClose={() => setCreating(false)}
        destination={destination}
      />
    </>
  );
}

/** Creates a workspace and opens its first page. */
export function NewWorkspaceModal({
  opened,
  onClose,
  destination = href.workspace,
}: {
  opened: boolean;
  onClose: () => void;
  destination?: Destination;
}) {
  const navigate = useNavigate();
  const t = useT();
  const client = useQueryClient();
  const [name, setName] = useState("");
  const create = useMutation({
    mutationFn: () =>
      request<{ workspace_name: string }>("/workspace/storage", {
        method: "POST",
        body: { name: name.trim(), action: "create" },
      }),
    onSuccess: (w) => {
      setName("");
      onClose();
      requestNavigation(() => navigate(destination(w.workspace_name)));
    },
    onSettled: () => void client.invalidateQueries({ queryKey: keys.workspaces() }),
  });
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title={t("workspace.new")}
      closeButtonProps={{ "aria-label": t("common.close") }}
      centered
    >
      <form
        aria-label={t("workspace.new")}
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <Stack gap="md">
          <TextInput
            label={t("workspace.name")}
            description={t("workspace.nameHelp")}
            placeholder="acme"
            value={name}
            onChange={(e) => setName(e.currentTarget.value)}
            required
            data-autofocus
          />
          {create.isError && <ErrorMessage error={create.error} />}
          <Group justify="flex-end">
            <Button variant="default" onClick={onClose}>
              {t("common.cancel")}
            </Button>
            <Button variant="filled" type="submit" disabled={create.isPending || !name.trim()}>
              {t("workspace.create")}
            </Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  );
}
