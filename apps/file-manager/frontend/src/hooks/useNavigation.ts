import { useCallback } from "react";
import { useFileStore } from "../stores/file.store";
import { useNavigationStore } from "../stores/navigation.store";
import { useSelectionStore } from "../stores/selection.store";
import { useUiStore } from "../stores/ui.store";
import { useConnectionStore } from "../stores/connection.store";

export function useNavigation() {
  const showHidden = useUiStore((s) => s.showHidden);
  const fetchDirectory = useFileStore((s) => s.fetchDirectory);
  const currentPath = useFileStore((s) => s.currentPath);
  const clearSelection = useSelectionStore((s) => s.clearSelection);
  const navTo = useNavigationStore((s) => s.navigateTo);
  const navBack = useNavigationStore((s) => s.goBack);
  const navForward = useNavigationStore((s) => s.goForward);
  const navUp = useNavigationStore((s) => s.goUp);
  const canGoBack = useNavigationStore((s) => s.canGoBack);
  const canGoForward = useNavigationStore((s) => s.canGoForward);
  const connected = useConnectionStore((s) => s.connected);

  const navigate = useCallback(
    (path: string) => {
      if (!connected) return;
      navTo(path);
      clearSelection();
      fetchDirectory(path, showHidden);
    },
    [connected, navTo, clearSelection, fetchDirectory, showHidden],
  );

  const goBack = useCallback(() => {
    const path = navBack();
    if (path) {
      clearSelection();
      fetchDirectory(path, showHidden);
    }
  }, [navBack, clearSelection, fetchDirectory, showHidden]);

  const goForward = useCallback(() => {
    const path = navForward();
    if (path) {
      clearSelection();
      fetchDirectory(path, showHidden);
    }
  }, [navForward, clearSelection, fetchDirectory, showHidden]);

  const activeConnection = useConnectionStore((s) => s.activeConnection);

  const goUp = useCallback(() => {
    const rootPath = activeConnection?.root_path || "/";
    // Don't go above the connection root
    if (currentPath === rootPath) return;
    const path = navUp(currentPath);
    if (path && path.startsWith(rootPath)) {
      navigate(path);
    } else {
      navigate(rootPath);
    }
  }, [navUp, currentPath, navigate, activeConnection]);

  const refresh = useCallback(() => {
    if (currentPath) {
      fetchDirectory(currentPath, showHidden);
    }
  }, [currentPath, fetchDirectory, showHidden]);

  return { navigate, goBack, goForward, goUp, refresh, canGoBack, canGoForward };
}
