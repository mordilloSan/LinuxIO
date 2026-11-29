import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo, useState, type ChangeEvent } from "react";

import { linuxio, openContainerStream, useStreamMux } from "@/api";
import GeneralDialog from "@/components/dialog/GeneralDialog";
import ComponentLoader from "@/components/loaders/ComponentLoader";
import TerminalContextMenu from "@/components/terminal/TerminalContextMenu";
import AppButton from "@/components/ui/AppButton";
import {
  AppDialogActions,
  AppDialogContent,
  AppDialogTitle,
} from "@/components/ui/AppDialog";
import AppSelect from "@/components/ui/AppSelect";
import { useLiveStream } from "@/hooks/useLiveStream";
import { useTerminalContextMenu } from "@/hooks/useTerminalContextMenu";
import { useXtermStreamTerminal } from "@/hooks/useXtermStreamTerminal";
import { useAppTheme } from "@/theme";

import "@xterm/xterm/css/xterm.css";
import "@/components/terminal/terminal-tokens.css";

interface Props {
  containerId: string;
  containerName?: string;
  onClose: () => void;
  onExited?: () => void;
  open: boolean;
}
const TerminalDialog = ({
  open,
  onClose,
  onExited,
  containerId,
  containerName,
}: Props) => {
  const { streamRef, openStream, closeStream } = useLiveStream();
  const [selectedShell, setSelectedShell] = useState<string | null>(null);
  const { isOpen } = useStreamMux();
  const theme = useAppTheme();

  // Fetch available shells when dialog opens
  const {
    data: shells,
    isLoading: loadingShells,
    isFetched: hasFetchedShells,
  } = useQuery({
    ...linuxio.terminal.list_shells({ containerId }),
    enabled: open && !!containerId,
  });
  const availableShells = useMemo(() => {
    if (!shells) return [];
    return shells.filter((s) => s && typeof s === "string" && s.trim() !== "");
  }, [shells]);
  const activeShell = useMemo(() => {
    if (selectedShell && availableShells.includes(selectedShell)) {
      return selectedShell;
    }
    return availableShells[0] ?? "";
  }, [selectedShell, availableShells]);
  const terminalOptions = useMemo(
    () => ({
      fontFamily: "monospace",
      fontSize: 15,
    }),
    [],
  );
  const handleDialogEntered = useCallback(() => {
    setSelectedShell(null);
  }, []);
  const handleDialogExited = useCallback(() => {
    closeStream();
    setSelectedShell(null);
    onExited?.();
  }, [closeStream, onExited]);

  const {
    containerRef: termRef,
    terminalRef,
    writeData,
  } = useXtermStreamTerminal({
    // xterm's theme option takes resolved colours, not CSS variables.
    background: theme.palette.background.default,
    enabled: open && availableShells.length > 0 && !!activeShell && isOpen,
    focusDelayMs: 200,
    // xterm's theme option takes resolved colours, not CSS variables.
    foreground: theme.palette.text.primary,
    // Escape is the shell's (vi, less, a readline in vi mode) while the
    // terminal has the focus; the Close button closes the dialog, and so
    // does Escape once the shell has ended.
    onReady: (terminal) => {
      const opened = openStream({
        open: () =>
          openContainerStream(
            containerId,
            activeShell,
            terminal.cols,
            terminal.rows,
          ),
        onData: writeData,
        onClose: () => {
          terminal.write("\r\n[The shell has ended.]\r\n");
          // No shell is left to take the keys: Escape and Tab go back to
          // the dialog, so the keyboard alone can close it (exit, Escape).
          terminal.blur();
        },
      });
      if (opened && streamRef.current) {
        streamRef.current.resize(terminal.cols, terminal.rows);
      }

      return () => {
        closeStream();
      };
    },
    readyMode: "timeout",
    sessionKey: `${containerId}:${activeShell}`,
    streamRef,
    terminalOptions,
  });

  const {
    contextMenu,
    handleCloseContextMenu,
    handleContextMenu,
    handleCopy,
    handlePaste,
  } = useTerminalContextMenu({
    terminalRef,
  });

  // Shell picker handler
  const handleShellChange = (e: ChangeEvent<HTMLSelectElement>) => {
    const newShell = e.target.value;
    closeStream();
    setSelectedShell(newShell);
  };

  // Dialog close handler
  const handleDialogClose = () => {
    closeStream();
    onClose();
  };
  return (
    <GeneralDialog
      fullWidth
      maxWidth="md"
      onClose={handleDialogClose}
      open={open}
      slotProps={{
        transition: {
          onEntered: handleDialogEntered,
          onExited: handleDialogExited,
        },
      }}
    >
      <AppDialogTitle>
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            gap: "var(--app-space-8)",
          }}
        >
          <span>
            {containerName ? `Shell for ${containerName}` : "Container Shell"}
          </span>
          <AppSelect
            disabled={!isOpen || availableShells.length === 0}
            onChange={handleShellChange}
            style={{ minWidth: 80 }}
            value={activeShell}
            variant="standard"
          >
            {availableShells.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </AppSelect>
        </div>
      </AppDialogTitle>
      <AppDialogContent
        flush
        style={{
          minHeight: 350,
          maxHeight: 600,
          fontFamily: "Fira Mono, monospace",
          background: "var(--app-palette-background-default)",
        }}
      >
        {loadingShells ? (
          <div
            style={{
              padding: "var(--app-space-12)",
              textAlign: "center",
            }}
          >
            <ComponentLoader />
          </div>
        ) : hasFetchedShells && availableShells.length === 0 ? (
          <div
            style={{
              padding: "var(--app-space-12)",
              color: "var(--app-palette-error-main)",
              textAlign: "center",
            }}
          >
            No shell available in this container.
            <br />
            (Try installing <b>bash</b> or <b>sh</b> in your container.)
          </div>
        ) : availableShells.length > 0 ? (
          <div
            className="app-focus-ring"
            onContextMenu={handleContextMenu}
            ref={termRef}
            style={{
              width: "100%",
              minHeight: 350,
              height: 420,
              background: "var(--app-palette-background-default)",
            }}
            tabIndex={0}
          />
        ) : null}
        <TerminalContextMenu
          contextMenu={contextMenu}
          onClose={handleCloseContextMenu}
          onCopy={handleCopy}
          onPaste={handlePaste}
        />
      </AppDialogContent>
      <AppDialogActions>
        <AppButton onClick={handleDialogClose}>Close</AppButton>
      </AppDialogActions>
    </GeneralDialog>
  );
};
export default TerminalDialog;
