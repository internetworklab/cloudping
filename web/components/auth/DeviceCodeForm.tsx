"use client";
import type { FormEvent } from "react";
import { Box, Button, TextField } from "@mui/material";

export interface DeviceCodeFormProps {
  value: string;
  /** Validation message; the hint replaces it while the value is acceptable. */
  error?: string | null;
  autoFocus?: boolean;
  disabled?: boolean;
  onChange: (value: string) => void;
  onSubmit: () => void;
}

/** Labelled code field with an explicit submit; Enter submits the same way as the button. */
export function DeviceCodeForm({ value, error, autoFocus = false, disabled = false, onChange, onSubmit }: DeviceCodeFormProps) {
  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    onSubmit();
  };
  return (
    <Box component="form" noValidate onSubmit={handleSubmit} sx={{ display: "flex", flexDirection: "column", gap: 2 }}>
      <TextField
        id="cp-device-code"
        name="user_code"
        label="Code from terminal"
        value={value}
        onChange={(event) => onChange(event.target.value)}
        error={Boolean(error)}
        helperText={error ?? "Enter the code from terminal, for example ABCD-EFGH."}
        autoFocus={autoFocus}
        disabled={disabled}
        fullWidth
        slotProps={{
          htmlInput: {
            autoComplete: "off",
            autoCapitalize: "characters",
            autoCorrect: "off",
            spellCheck: false,
            enterKeyHint: "go",
            className: "cp-mono",
            sx: { fontSize: 16, letterSpacing: "0.08em" },
          },
        }}
      />
      <Button
        type="submit"
        variant="contained"
        size="large"
        disabled={disabled}
        fullWidth
      >
        Continue
      </Button>
    </Box>
  );
}
