interface SharpSwitchProps {
  checked: boolean;
  onToggle: () => void;
  ariaLabel: string;
  disabled?: boolean;
  pending?: boolean;
  testId?: string;
}

export function SharpSwitch({
  checked,
  onToggle,
  ariaLabel,
  disabled = false,
  pending = false,
  testId,
}: SharpSwitchProps) {
  return (
    <button
      type="button"
      className={`sharp-switch${pending ? " is-pending" : ""}`}
      role="switch"
      aria-label={ariaLabel}
      aria-checked={checked}
      aria-busy={pending || undefined}
      disabled={disabled || pending}
      data-testid={testId}
      onClick={onToggle}
    >
      <span className="sharp-switch-thumb" />
    </button>
  );
}
