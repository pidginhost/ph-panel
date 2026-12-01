import { Component, type ErrorInfo, type ReactNode } from "react";

interface Props {
  children: ReactNode;
}

interface State {
  err?: Error;
}

// Top-level error boundary. Catches render-time errors anywhere below it so
// a single bad component does not blank the whole app. The fallback UI is
// intentionally minimal; once a feature owns its surface it can wrap its
// own boundary with a richer reset action.
export class ErrorBoundary extends Component<Props, State> {
  state: State = {};

  static getDerivedStateFromError(err: Error): State {
    return { err };
  }

  componentDidCatch(err: Error, info: ErrorInfo): void {
    // Keep this loud in dev tools; production telemetry hooks land later.
    console.error("webmail error boundary:", err, info.componentStack);
  }

  render(): ReactNode {
    if (this.state.err) {
      return (
        <div role="alert" className="p-6">
          <h2 className="text-lg font-semibold">Something went wrong.</h2>
          <pre className="text-xs mt-2 overflow-auto">
            {this.state.err.message}
          </pre>
        </div>
      );
    }
    return this.props.children;
  }
}
