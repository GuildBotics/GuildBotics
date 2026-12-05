import { Alert } from "@mantine/core";
import { CircleX, TriangleAlert } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

export function AlertBand({
  tone,
  title,
  children,
  onClose,
  closeDisabled,
}: {
  tone: "warning" | "danger";
  title: string;
  children?: ReactNode;
  onClose?: () => void;
  closeDisabled?: boolean;
}) {
  const { t } = useTranslation();
  const Icon = tone === "danger" ? CircleX : TriangleAlert;
  return (
    <Alert
      className="alert-band"
      color={tone}
      icon={<Icon size={18} aria-hidden="true" />}
      title={title}
      withCloseButton={Boolean(onClose)}
      onClose={onClose}
      closeButtonLabel={t("common.close")}
      attributes={{ closeButton: { disabled: closeDisabled } }}
    >
      {children}
    </Alert>
  );
}
