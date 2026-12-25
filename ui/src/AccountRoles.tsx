import { useState } from "react";
import type { Role } from "./dropApi";

export const accountRoles = ["user", "builder", "admin"] as const satisfies readonly Role[];

/** Human-friendly role label shown across the Drop UI. */
export function roleLabel(role?: string): string {
  if (role === "builder" || role === "developer") return "Builder";
  if (role === "admin") return "Admin";
  if (role === "user") return "User";
  return role ? role[0].toUpperCase() + role.slice(1) : "";
}

export function RoleOptions({ includeAdmin = true }: { includeAdmin?: boolean }) {
  return accountRoles.filter(role => includeAdmin || role !== "admin").map(role => <option key={role} value={role}>
    {roleLabel(role)}
  </option>);
}

export function WaitlistInvitation({ disabled, label, onInvite }: {
  disabled: boolean;
  label: string;
  onInvite: (role: Role) => void;
}) {
  const [role, setRole] = useState<Role>("user");
  return <form className="directory-access" onSubmit={e => {
    e.preventDefault();
    onInvite(role);
  }}>
    <label>Role on approval
      <select value={role} disabled={disabled} onChange={e => setRole(e.target.value as Role)}>
        <RoleOptions />
      </select>
    </label>
    <button className="primary" disabled={disabled}>{label}</button>
  </form>;
}
