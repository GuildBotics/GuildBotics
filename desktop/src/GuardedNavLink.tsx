import { Tooltip } from "@mantine/core";
import type { ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { requestNavigation } from "./navigationGuard";
import { useSidebarCompact } from "./ui/AppShell";
import { AttentionDot } from "./ui/AttentionDot";

// A NavLink that routes through the app-wide navigation guard so a page with
// unsaved changes (e.g. the command editor) can confirm before the sidebar
// discards its buffer.
export function GuardedNavLink({
  to,
  active,
  icon,
  label,
  attention,
  children,
}: {
  to: string;
  active?: boolean;
  icon: ReactNode;
  label: string;
  /** Why the page needs a look now, shown as a dot; it stays until the reason is gone. */
  attention?: string;
  children?: ReactNode;
}) {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const compact = useSidebarCompact();
  const isActive = active || pathname === to;
  return (
    <Tooltip
      label={
        <>
          {compact && <div>{label}</div>}
          {attention}
        </>
      }
      position="right"
      disabled={!compact && !attention}
    >
      <Link
        to={to}
        aria-current={isActive ? "page" : undefined}
        className="nav-item"
        onClick={(event) => {
          if (
            event.button !== 0 ||
            event.metaKey ||
            event.ctrlKey ||
            event.shiftKey ||
            event.altKey
          )
            return;
          event.preventDefault();
          requestNavigation(() => navigate(to));
        }}
      >
        {icon}
        <span className="nav-item-label">{label}</span>
        {children}
        {attention && (
          // The entry's own tooltip says why, wherever the pointer is on it.
          <span className="nav-status-indicator" style={{ pointerEvents: "none" }}>
            <AttentionDot label={attention} />
          </span>
        )}
      </Link>
    </Tooltip>
  );
}
