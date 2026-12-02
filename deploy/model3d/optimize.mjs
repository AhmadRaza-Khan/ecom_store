// GLB optimization with glTF Transform: duplicate data merged, unused data
// removed, meshes joined where they can be, geometry compressed with
// meshopt (EXT_meshopt_compression), textures at most 2048 px as WebP.
import { NodeIO } from "@gltf-transform/core";
import { ALL_EXTENSIONS } from "@gltf-transform/extensions";
import { dedup, flatten, instance, join, meshopt, prune, resample, textureCompress, weld } from "@gltf-transform/functions";
import draco3d from "draco3dgltf";
import { MeshoptDecoder, MeshoptEncoder } from "meshoptimizer";
import sharp from "sharp";

let io;

async function getIO() {
  if (io) return io;
  await Promise.all([MeshoptDecoder.ready, MeshoptEncoder.ready]);
  io = new NodeIO().registerExtensions(ALL_EXTENSIONS).registerDependencies({
    "meshopt.decoder": MeshoptDecoder,
    "meshopt.encoder": MeshoptEncoder,
    "draco3d.decoder": await draco3d.createDecoderModule(),
  });
  return io;
}

export const MAX_TEXTURE = 2048;

export async function optimize(glb) {
  const io = await getIO();
  const doc = await io.readBinary(new Uint8Array(glb));
  // Draco is decoded on read; the output uses meshopt instead.
  for (const ext of doc.getRoot().listExtensionsUsed()) {
    if (ext.extensionName === "KHR_draco_mesh_compression") ext.dispose();
  }
  await doc.transform(
    dedup(),
    instance({ min: 5 }),
    flatten(),
    join(),
    weld(),
    resample(),
    prune(),
    textureCompress({ encoder: sharp, targetFormat: "webp", resize: [MAX_TEXTURE, MAX_TEXTURE], quality: 85 }),
    meshopt({ encoder: MeshoptEncoder, level: "medium" }),
  );
  return Buffer.from(await io.writeBinary(doc));
}
