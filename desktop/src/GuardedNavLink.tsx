import { Tooltip } from "@mantine/core";
import type { ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { requestNavigation } from "./navigationGuard";
import { useSidebarCompact } from "./ui/AppShell";

// A NavLink that routes through the app-wide navigation guard so a page with
// unsaved changes (e.g. the command editor) can confirm before the sidebar
// discards its buffer.
export function GuardedNavLink({
  to,
  active,
  icon,
  label,
  children,
}: {
  to: string;
  active?: boolean;
  icon: ReactNode;
  label: string;
  children?: ReactNode;
}) {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const compact = useSidebarCompact();
  const isActive = active || pathname === to;
  return (
    <Tooltip label={label} position="right" disabled={!compact}>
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
      </Link>
    </Tooltip>
  );
}
