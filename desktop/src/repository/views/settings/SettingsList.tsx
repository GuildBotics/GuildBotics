import { Stack } from "@mantine/core";
import {
  createContext,
  useContext,
  useLayoutEffect,
  useState,
  type ComponentProps,
  type ReactNode,
} from "react";
import { DisclosureRow, DisclosureButton } from "../../../ui/Disclosure";
import { useConfirmation } from "../../components/Confirmation";
import { useT } from "../../i18n";

const Changes = createContext<Set<symbol> | null>(null);
const Guard = createContext<(change: () => void) => void>((change) => change());

// Editors on different tabs can have independent drafts, including invalid input.
export function useUnsavedChanges(dirty: boolean) {
  const changes = useContext(Changes);
  useLayoutEffect(() => {
    if (!changes || !dirty) return;
    const id = Symbol();
    changes.add(id);
    return () => {
      changes.delete(id);
    };
  }, [changes, dirty]);
}

export function useSettingsGuard(isDirty?: () => boolean) {
  const [changes] = useState(() => new Set<symbol>());
  const { ask, dialog } = useConfirmation();
  const t = useT();
  function guard(change: () => void) {
    if (changes.size || isDirty?.()) {
      ask({
        label: t("settings.discard"),
        message: t("settings.discardPrompt"),
        danger: true,
        onConfirm: change,
      });
    } else change();
  }
  return { changes, guard, dialog };
}

export function SettingsList(props: ComponentProps<typeof Stack>) {
  const protection = useSettingsGuard();
  return <GuardedSettingsList {...props} protection={protection} />;
}

export function GuardedSettingsList({
  protection: { changes, guard, dialog },
  ...props
}: ComponentProps<typeof Stack> & { protection: ReturnType<typeof useSettingsGuard> }) {
  return (
    <Changes.Provider value={changes}>
      <Guard.Provider value={guard}>
        <Stack {...props} role="list" />
        {dialog}
      </Guard.Provider>
    </Changes.Provider>
  );
}

export function SettingsRow({
  name,
  open,
  disabled,
  onToggle,
  children,
  ...props
}: {
  name: string;
  open: boolean;
  disabled?: boolean;
  onToggle: () => void;
  children: ReactNode;
  className: string;
}) {
  const guard = useContext(Guard);
  const t = useT();
  return (
    <DisclosureRow {...props}>
      <DisclosureButton
        label={t("common.editNamed", { name })}
        open={open}
        disabled={disabled}
        onToggle={() => guard(onToggle)}
      />
      {children}
    </DisclosureRow>
  );
}
