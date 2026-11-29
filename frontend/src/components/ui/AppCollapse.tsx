import { useEffect, useState, type ReactNode } from "react";

import {
  EASING_STANDARD_CSS,
  TRANSITION_DURATION_FAST_MS,
} from "@/theme/constants";

import "./app-collapse.css";

interface AppCollapseProps {
  children: ReactNode;
  in: boolean;
  unmountOnExit?: boolean;
}

const AppCollapse = ({
  in: isOpen,
  unmountOnExit = false,
  children,
}: AppCollapseProps) => {
  const [mounted, setMounted] = useState(isOpen);
  // Open and done growing: only then may the content reach past the edge,
  // as a card's hover lift and shadow do.
  const [settled, setSettled] = useState(isOpen);

  useEffect(() => {
    if (isOpen) {
      // Two frames: the browser must paint the collapsed state first,
      // or a freshly remounted element pops open without transitioning.
      let secondFrameId: number | undefined;
      const frameId = window.requestAnimationFrame(() => {
        secondFrameId = window.requestAnimationFrame(() => {
          setMounted(true);
        });
      });
      return () => {
        window.cancelAnimationFrame(frameId);
        if (secondFrameId !== undefined) {
          window.cancelAnimationFrame(secondFrameId);
        }
      };
    }

    if (!mounted || !unmountOnExit) {
      return undefined;
    }

    const timerId = window.setTimeout(() => {
      setMounted(false);
    }, TRANSITION_DURATION_FAST_MS);

    return () => window.clearTimeout(timerId);
  }, [isOpen, mounted, unmountOnExit]);

  // Remounted elements must render closed until the collapsed state has
  // painted; permanently-mounted ones can open immediately.
  const open = isOpen && (mounted || !unmountOnExit);

  // Closing clips at once, so a reopening that starts part-way through the
  // close waits for its own transition to end.
  if (settled && !open) setSettled(false);

  if (!isOpen && !mounted && unmountOnExit) return null;

  return (
    <div
      className={`app-collapse ${open ? "app-collapse--open" : ""}`}
      onTransitionEnd={(event) => {
        // The content's own transitions bubble up here too.
        if (open && event.target === event.currentTarget) setSettled(true);
      }}
      style={{
        transition: `grid-template-rows ${TRANSITION_DURATION_FAST_MS}ms ${EASING_STANDARD_CSS}`,
      }}
    >
      <div
        className={`app-collapse__inner ${settled ? "app-collapse__inner--settled" : ""}`}
      >
        {children}
      </div>
    </div>
  );
};

export default AppCollapse;
