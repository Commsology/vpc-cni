import '@testing-library/jest-dom';

// Mock @openshift-console/dynamic-plugin-sdk
jest.mock('@openshift-console/dynamic-plugin-sdk', () => ({
  consoleFetch: jest.fn(),
  useK8sWatchResource: jest.fn(() => [[], true, undefined]),
  k8sCreate: jest.fn(),
  k8sUpdate: jest.fn(),
  k8sDelete: jest.fn(),
  k8sGet: jest.fn(),
  k8sPatch: jest.fn(),
  k8sList: jest.fn(),
  useAccessReview: jest.fn(() => [true, false]),
}));

// ── React Flow (reactflow) jsdom mocks ──
// React Flow measures the DOM via APIs jsdom lacks. These are the standard
// mocks from the React Flow testing guide; without them <ReactFlow> renders
// nothing and node/pane click handlers never mount.
class ResizeObserverMock {
  callback: ResizeObserverCallback;
  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
  }
  observe(target: Element) {
    this.callback([{ target } as ResizeObserverEntry], this as unknown as ResizeObserver);
  }
  unobserve() {}
  disconnect() {}
}
(global as Record<string, unknown>).ResizeObserver = ResizeObserverMock;

class DOMMatrixReadOnlyMock {
  m22: number;
  constructor(transform?: string) {
    const scale = transform?.match(/scale\(([\d.]+)\)/)?.[1];
    this.m22 = scale !== undefined ? +scale : 1;
  }
}
(global as Record<string, unknown>).DOMMatrixReadOnly = DOMMatrixReadOnlyMock;

Object.defineProperties(global.HTMLElement.prototype, {
  offsetHeight: {
    get(this: HTMLElement) {
      return parseFloat(this.style.height) || 1;
    },
    configurable: true,
  },
  offsetWidth: {
    get(this: HTMLElement) {
      return parseFloat(this.style.width) || 1;
    },
    configurable: true,
  },
});

(global.SVGElement.prototype as unknown as { getBBox: () => DOMRect }).getBBox = () =>
  ({ x: 0, y: 0, width: 0, height: 0 }) as DOMRect;
