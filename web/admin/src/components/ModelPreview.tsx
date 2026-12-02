// A 3D model preview (specs-v2/68): <model-viewer>, loaded only when a
// preview is opened. Decoders come from this app (public/model-viewer).
import { useEffect, useState } from "react";
import { Spinner } from "./ui";

let loading: Promise<unknown> | null = null;
function loadViewer() {
  if (!loading) {
    const w = self as unknown as { ModelViewerElement?: Record<string, string> };
    w.ModelViewerElement = { ...(w.ModelViewerElement ?? {}), dracoDecoderLocation: "/model-viewer/draco/", ktx2TranscoderLocation: "/model-viewer/basis/" };
    loading = import("@google/model-viewer");
  }
  return loading;
}

export function ModelPreview({ src, poster, alt }: { src: string; poster?: string; alt: string }) {
  const [ready, setReady] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let live = true;
    loadViewer().then(() => live && setReady(true), () => live && setFailed(true));
    return () => { live = false; };
  }, []);
  if (failed) return poster ? <img src={poster} alt={alt} className="aspect-square w-full rounded-lg bg-stone-100 object-contain" /> : null;
  if (!ready) return <div className="flex aspect-square w-full items-center justify-center rounded-lg bg-stone-100"><Spinner /></div>;
  return (
    <model-viewer src={src} poster={poster} alt={alt} camera-controls="" touch-action="pan-y" shadow-intensity="1"
      style={{ width: "100%", aspectRatio: "1", background: "#f5f5f4", borderRadius: "0.5rem" }} />
  );
}

declare module "react" {
  // eslint-disable-next-line @typescript-eslint/no-namespace
  namespace JSX {
    interface IntrinsicElements {
      "model-viewer": React.DetailedHTMLProps<React.HTMLAttributes<HTMLElement>, HTMLElement> & {
        src: string; poster?: string; alt?: string; "camera-controls"?: string; "touch-action"?: string; "shadow-intensity"?: string;
      };
    }
  }
}
