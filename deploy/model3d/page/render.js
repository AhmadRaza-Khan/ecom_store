// Runs in headless Chromium (server.mjs): loads a GLB the way the storefront
// viewer does (three.js), renders a poster from model-viewer's default
// camera angle, and exports USDZ for iOS Quick Look.
import * as THREE from "three";
import { RoomEnvironment } from "three/addons/environments/RoomEnvironment.js";
import { USDZExporter } from "three/addons/exporters/USDZExporter.js";
import { MeshoptDecoder } from "three/addons/libs/meshopt_decoder.module.js";
import { DRACOLoader } from "three/addons/loaders/DRACOLoader.js";
import { GLTFLoader } from "three/addons/loaders/GLTFLoader.js";
import { KTX2Loader } from "three/addons/loaders/KTX2Loader.js";

const renderer = new THREE.WebGLRenderer({ antialias: true, alpha: true, preserveDrawingBuffer: true });
renderer.toneMapping = THREE.NeutralToneMapping;
renderer.outputColorSpace = THREE.SRGBColorSpace;
renderer.setPixelRatio(1);
const pmrem = new THREE.PMREMGenerator(renderer);
const environment = pmrem.fromScene(new RoomEnvironment(), 0.04).texture;

function loader() {
  const l = new GLTFLoader();
  l.setDRACOLoader(new DRACOLoader().setDecoderPath("/three/examples/jsm/libs/draco/gltf/"));
  l.setKTX2Loader(new KTX2Loader().setTranscoderPath("/three/examples/jsm/libs/basis/").detectSupport(renderer));
  l.setMeshoptDecoder(MeshoptDecoder);
  return l;
}

const load = (token) => loader().loadAsync(`/blob/${token}`);

function base64(buf) {
  const bytes = new Uint8Array(buf);
  let s = "";
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(s);
}

window.poster = async (token, size) => {
  const gltf = await load(token);
  const scene = new THREE.Scene();
  scene.environment = environment;
  scene.add(gltf.scene);
  const sphere = new THREE.Box3().setFromObject(gltf.scene).getBoundingSphere(new THREE.Sphere());
  const r = Math.max(sphere.radius, 1e-4);
  // model-viewer's default orbit: in front, 75° from the top, framed to fit.
  const fov = 30;
  const camera = new THREE.PerspectiveCamera(fov, 1, r / 100, r * 100);
  const dist = (r / Math.sin(THREE.MathUtils.degToRad(fov / 2))) * 1.02;
  const phi = THREE.MathUtils.degToRad(75);
  camera.position.set(sphere.center.x, sphere.center.y + dist * Math.cos(phi), sphere.center.z + dist * Math.sin(phi));
  camera.lookAt(sphere.center);
  renderer.setSize(size, size, false);
  renderer.setClearColor(0xffffff, 0);
  renderer.render(scene, camera);
  return renderer.domElement.toDataURL("image/png").split(",")[1];
};

window.usdz = async (token) => {
  const gltf = await load(token);
  const out = await new USDZExporter().parseAsync(gltf.scene, {
    quickLookCompatible: true,
    maxTextureSize: 2048,
    ar: { anchoring: { type: "plane" }, planeAnchoring: { alignment: "horizontal" } },
    includeAnchoringProperties: true,
  });
  return base64(out);
};

window.ready = true;
