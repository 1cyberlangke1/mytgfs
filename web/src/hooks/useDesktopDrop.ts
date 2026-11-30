import { useEffect, useRef } from 'react';
import { collectDroppedFiles } from '../utils/dropEntries';
import type { UploadSource } from '../utils/uploadPlan';

/**
 * useDesktopDrop 让整个窗口都能接收从系统资源管理器拖进来的文件/文件夹。
 *
 * 输入：onSources 收到展开后的上传来源（复用现有上传清单）；
 *       notifyError 读取拖放内容失败时的提示
 * 输出：无（在 window 捕获阶段挂全局拖放监听，卸载时清理）
 * 预期：
 *   - 只对外部文件拖放（types 含 Files）生效，站内拖拽（移动文件）原样放行
 *   - 捕获阶段抢在 Wails 挂在 documentElement 冒泡阶段的监听之前设 copy 光标
 *     并截断传播，避免它在 EnableFileDrop=false 时把光标设成禁止
 *   - drop 时把 DataTransfer 交给 collectDroppedFiles（含文件夹递归），
 *     再回调 onSources 复用现有 UploadPlanDialog，不新增任何上传逻辑
 */
export function useDesktopDrop(p: {
  onSources: (sources: UploadSource[]) => void;
  notifyError: () => void;
}) {
  // 回调用 ref 保存： handlers 每次渲染都是新函数，effect 只需挂一次监听
  const callbacks = useRef(p);
  callbacks.current = p;

  useEffect(() => {
    const isFileDrag = (dt: DataTransfer | null) => !!dt && Array.from(dt.types).includes('Files');

    // allowCopy 在捕获阶段改写光标并截断，使 Wails 的冒泡监听拿不到事件。
    // 输入：拖放事件；输出：无；预期：光标变复制、默认导航被阻止、事件不下传
    const allowCopy = (e: DragEvent) => {
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
      e.stopPropagation();
    };

    const onEnter = (e: DragEvent) => {
      if (isFileDrag(e.dataTransfer)) allowCopy(e);
    };
    const onOver = (e: DragEvent) => {
      if (isFileDrag(e.dataTransfer)) allowCopy(e);
    };
    const onDrop = (e: DragEvent) => {
      if (!isFileDrag(e.dataTransfer)) return;
      allowCopy(e);
      // collectDroppedFiles 同步读取 webkitGetAsEntry 引用后再异步展开，
      // 因此必须在 drop 事件内立即调用，不能延后到 Promise 里才读 DataTransfer
      void collectDroppedFiles(e.dataTransfer!)
        .then((sources) => {
          if (sources.length > 0) callbacks.current.onSources(sources);
        })
        .catch(() => callbacks.current.notifyError());
    };

    // 第三个参数 true = 捕获阶段：window 是最先看到事件的节点
    window.addEventListener('dragenter', onEnter, true);
    window.addEventListener('dragover', onOver, true);
    window.addEventListener('drop', onDrop, true);
    return () => {
      window.removeEventListener('dragenter', onEnter, true);
      window.removeEventListener('dragover', onOver, true);
      window.removeEventListener('drop', onDrop, true);
    };
  }, []);
}
