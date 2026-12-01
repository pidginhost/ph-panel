export function createSingleFlight() {
  let active: Promise<void> | undefined;

  return (task: () => Promise<void>): Promise<void> => {
    if (!active) {
      active = Promise.resolve()
        .then(task)
        .finally(() => {
          active = undefined;
        });
    }
    return active;
  };
}
