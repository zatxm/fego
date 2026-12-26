package org.fego;

import android.app.Activity;
import android.content.*;
import android.content.ClipboardManager;
import android.graphics.*;
import android.os.*;
import android.text.*;
import android.view.*;
import android.view.accessibility.*;
import android.view.inputmethod.*;
import android.widget.*;
import java.lang.ref.WeakReference;
import java.nio.charset.StandardCharsets;
import java.util.ArrayDeque;
import java.util.Arrays;
import java.util.HashMap;
import java.util.Iterator;
import java.util.Map;
import org.json.*;

public final class FegoActivity extends Activity {
  static {
    System.loadLibrary("fego");
  }

  static native void start();

  static native byte[] frame(
      Surface view, int width, int height, float scale, boolean reset, int accessible);

  static native void pointer(int kind, float x, float y, float dx, float dy, int mods);

  static native void touch(int kind, float x, float y);

  static native void event(int kind, byte[] text, int flags, long id);

  static native void edit(byte[] text, int start, int end);

  static byte[] bytes(String s) {
    return s.getBytes(StandardCharsets.UTF_8);
  }

  FegoCamera camera;
  Surface surface;
  Editor editor;
  FrameLayout root;
  boolean syncing;

  @Override
  public void onCreate(Bundle saved) {
    super.onCreate(saved);
    if (Build.VERSION.SDK_INT >= 30) getWindow().setDecorFitsSystemWindows(false);
    getWindow().setStatusBarColor(Color.WHITE);
    getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR);
    getWindow().setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE);
    root = new FrameLayout(this);
    surface = new Surface(this);
    editor = new Editor(this);
    root.addView(surface, new FrameLayout.LayoutParams(-1, -1));
    root.addView(editor, new FrameLayout.LayoutParams(1, 1));
    setContentView(root);
    // Android 15+ enforces edge-to-edge for recent target SDKs.
    root.setOnApplyWindowInsetsListener(
        (v, insets) -> {
          if (Build.VERSION.SDK_INT >= 30) {
            android.graphics.Insets bars =
                insets.getInsets(
                    WindowInsets.Type.systemBars()
                        | WindowInsets.Type.displayCutout()
                        | WindowInsets.Type.ime());
            v.setPadding(bars.left, bars.top, bars.right, bars.bottom);
          }
          return insets;
        });
    Surface.current = new WeakReference<>(surface);
    start();
    surface.requestFocus();
  }

  @Override
  public void onWindowFocusChanged(boolean on) {
    super.onWindowFocusChanged(on);
    event(3, null, on ? 1 : 0, 0);
  }

  @Override
  public void onBackPressed() {
    if (camera != null) { camera.close(-2); return; }
    event(5, null, 0, 0);
    surface.postInvalidateOnAnimation();
  }

  @Override
  protected void onResume() {
    super.onResume();
    // Android can reuse the view's display list without calling onDraw
    // when returning to an Activity with unchanged dimensions.
    surface.reset = true;
    surface.invalidate();
  }

  @Override
  public void onRequestPermissionsResult(int request, String[] permissions, int[] results) {
    super.onRequestPermissionsResult(request, permissions, results);
    if (camera != null && request == FegoCamera.PERMISSION) camera.permission(results);
  }

  @Override
  protected void onStop() {
    if (camera != null) camera.close(-2);
    surface.releaseTiles();
    super.onStop();
  }

  @Override
  protected void onDestroy() {
    if (Surface.current.get() == surface) {
      Surface.current.clear();
      if (isFinishing()) event(6, null, 0, 0);
    }
    super.onDestroy();
  }

  final class Editor extends EditText {
    boolean active;

    Editor(Context context) {
      super(context);
      setAlpha(0);
      setPadding(0, 0, 0, 0);
      setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
      setSingleLine(false);
      setOnEditorActionListener(
          (v, action, key) -> {
            if (key != null || action == EditorInfo.IME_NULL) return false;
            byte[] name = bytes(action == EditorInfo.IME_ACTION_NEXT ? "Tab" : "Enter");
            event(0, name, 0, 0);
            event(1, name, 0, 0);
            return true;
          });
      setTextSize(16);
      setVisibility(INVISIBLE);
      addTextChangedListener(
          new TextWatcher() {
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {}

            public void onTextChanged(CharSequence s, int start, int before, int count) {}

            public void afterTextChanged(Editable t) {
              changed();
            }
          });
    }

    void changed() {
      if (syncing || !active || getSelectionStart() < 0 || getSelectionEnd() < 0) return;
      String s = getText().toString();
      edit(
          bytes(s),
          s.codePointCount(0, getSelectionStart()),
          s.codePointCount(0, getSelectionEnd()));
    }

    @Override
    protected void onSelectionChanged(int start, int end) {
      super.onSelectionChanged(start, end);
      changed();
    }

    void update(JSONObject s) throws JSONException {
      boolean show = s.getBoolean("Active");
      InputMethodManager ime = (InputMethodManager) getSystemService(INPUT_METHOD_SERVICE);
      syncing = true;
      try {
        if (!show) {
          if (active) {
            active = false;
            ime.hideSoftInputFromWindow(getWindowToken(), 0);
            setText("");
            setVisibility(INVISIBLE);
            surface.requestFocus();
          }
          return;
        }
        int type =
            s.getBoolean("Numeric")
                ? InputType.TYPE_CLASS_NUMBER
                : InputType.TYPE_CLASS_TEXT
                    | (s.getBoolean("Password")
                        ? InputType.TYPE_TEXT_VARIATION_PASSWORD
                        : InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        if (getInputType() != type) {
          setInputType(type);
          if (active) ime.restartInput(this);
        }
        String text = s.getString("Text");
        if (!TextUtils.equals(getText(), text)) setText(text);
        int count = text.codePointCount(0, text.length());
        int a = text.offsetByCodePoints(0, Math.min(count, Math.max(0, s.getInt("Start"))));
        int b = text.offsetByCodePoints(0, Math.min(count, Math.max(0, s.getInt("End"))));
        if (getSelectionStart() != a || getSelectionEnd() != b) setSelection(a, b);
        JSONObject caret = s.getJSONObject("Caret").getJSONObject("Min");
        setTranslationX(caret.getInt("X"));
        setTranslationY(caret.getInt("Y"));
        if (!active) {
          active = true;
          setVisibility(VISIBLE);
          requestFocus();
          post(
              () -> {
                if (active) ime.showSoftInput(this, InputMethodManager.SHOW_IMPLICIT);
              });
        }
      } finally {
        syncing = false;
      }
    }
  }

  public static final class Surface extends View {
    static volatile WeakReference<Surface> current = new WeakReference<>(null);
    // Match bridge_android.c. A flat tile retains only its color.
    static final int TILE = 64;
    final FegoActivity app;
    final Paint paint = new Paint();
    final Paint solidPaint = new Paint();
    Bitmap[] tiles = new Bitmap[0];
    int[] colors = new int[0];
    int cols, visibleTiles, pointer = -1;
    boolean reset = true;
    final FegoAccess access;

    Surface(FegoActivity activity) {
      super(activity);
      app = activity;
      setFocusableInTouchMode(true);
      setImportantForAccessibility(IMPORTANT_FOR_ACCESSIBILITY_YES);
      access = new FegoAccess(this);
    }

    static boolean camera(long id, int action) {
      Surface view = current.get();
      if (view == null) return false;
      return new Handler(Looper.getMainLooper()).post(() -> FegoCamera.control(view.app, id, action));
    }

    static Surface currentView() {
      return current.get();
    }

    @Override
    protected void onAttachedToWindow() {
      super.onAttachedToWindow();
      access.manager.addAccessibilityStateChangeListener(access);
    }

    @Override
    protected void onDetachedFromWindow() {
      access.manager.removeAccessibilityStateChangeListener(access);
      super.onDetachedFromWindow();
    }

    static void wake() {
      Surface v = current.get();
      if (v != null) v.postInvalidateOnAnimation();
    }

    @Override
    protected void onSizeChanged(int w, int h, int ow, int oh) {
      int columns = (w + TILE - 1) / TILE;
      visibleTiles = columns * ((h + TILE - 1) / TILE);
      if (columns != cols) releaseTiles();
      else dropLayer();
      cols = columns;
      reset = true;
    }

    void releaseTiles() {
      removeCallbacks(settle);
      for (Bitmap tile : tiles) free(tile);
      tiles = new Bitmap[0];
      colors = new int[0];
      dropLayer();
      reset = true;
    }

    // A scrolled rectangle keeps its pixels in a layer translated by layerOffset.
    // Scrolling then moves the layer instead of rewriting and re-uploading tiles;
    // only newly exposed strips arrive as uploads.
    boolean layer;
    int layerX, layerY, layerW, layerH, layerOffset;
    final HashMap<Long, Bitmap> layerTiles = new HashMap<>();
    final HashMap<Long, Integer> layerColors = new HashMap<>();
    final ArrayDeque<Bitmap> spare = new ArrayDeque<>();
    final int[] layerState = new int[6];
    final Paint copy = new Paint();

    {
      copy.setXfermode(new PorterDuffXfermode(PorterDuff.Mode.SRC));
    }

    static long key(int col, int row) {
      return ((long) row << 32) | (col & 0xffffffffL);
    }

    int[] layerState() {
      layerState[0] = layer ? 1 : 0;
      layerState[1] = layerX;
      layerState[2] = layerY;
      layerState[3] = layerW;
      layerState[4] = layerH;
      layerState[5] = layerOffset;
      return layerState;
    }

    Bitmap spareTile() {
      Bitmap b = spare.poll();
      if (b == null) {
        b = Bitmap.createBitmap(TILE, TILE, Bitmap.Config.ARGB_8888);
        b.setDensity(Bitmap.DENSITY_NONE);
      }
      return b;
    }

    // Keep one tile row for the row that scrolls in next; free the rest now
    // instead of waiting for the garbage collector. Before Android 8 a frame
    // still being rendered may hold the pixels, so leave those to the collector.
    void recycle(Bitmap b) {
      if (b == null) return;
      if (spare.size() < cols) spare.push(b);
      else free(b);
    }

    static void free(Bitmap b) {
      if (b != null && Build.VERSION.SDK_INT >= 26) b.recycle();
    }

    // Layer tiles use layer coordinates: screen y minus layerOffset.
    Bitmap layerTile(int col, int row, int x, int y, int w, int h, int color) {
      long k = key(col, row);
      Bitmap tile = layerTiles.get(k);
      Integer solid = layerColors.get(k);
      boolean wholeTile = x == 0 && y == 0 && w == TILE && h == TILE;
      boolean matchingSolid = tile == null && (solid == null || solid == color);
      if (color != 0 && (wholeTile || matchingSolid)) {
        recycle(layerTiles.remove(k));
        layerColors.put(k, color);
        return null;
      }
      if (tile == null) {
        tile = spareTile();
        tile.eraseColor(solid != null ? solid : 0);
        layerColors.remove(k);
        layerTiles.put(k, tile);
      }
      return tile;
    }

    // A second after scrolling stops, the layer's pixels return to the screen
    // tiles and its extra tiles are freed.
    final Runnable settle =
        () -> {
          if (layer) {
            flattenLayer();
            invalidate();
          }
        };

    boolean scroll(int x, int y, int w, int h, int dy) {
      if (!layer || x != layerX || y != layerY || w != layerW || h != layerH) {
        flattenLayer();
        createLayer(x, y, w, h);
      }
      removeCallbacks(settle);
      postDelayed(settle, 1000);
      layerOffset += dy;
      // Drop tiles that left the visible part of the layer.
      int top = layerY - layerOffset, bottom = layerY + layerH - layerOffset;
      for (Iterator<Map.Entry<Long, Bitmap>> it = layerTiles.entrySet().iterator(); it.hasNext(); ) {
        Map.Entry<Long, Bitmap> e = it.next();
        int row = (int) (e.getKey() >> 32);
        if (row * TILE >= bottom || (row + 1) * TILE <= top) {
          recycle(e.getValue());
          it.remove();
        }
      }
      for (Iterator<Long> it = layerColors.keySet().iterator(); it.hasNext(); ) {
        int row = (int) (it.next() >> 32);
        if (row * TILE >= bottom || (row + 1) * TILE <= top) it.remove();
      }
      return true;
    }

    // The new layer starts with the screen pixels inside its rectangle.
    void createLayer(int x, int y, int w, int h) {
      layer = true;
      layerX = x;
      layerY = y;
      layerW = w;
      layerH = h;
      layerOffset = 0;
      for (int row = y / TILE; row <= (y + h - 1) / TILE; row++) {
        for (int col = x / TILE; col <= (x + w - 1) / TILE; col++) {
          int i = row * cols + col;
          if (col >= cols || i >= Math.min(visibleTiles, tiles.length)) continue;
          int x0 = col * TILE, y0 = row * TILE;
          // The layer hides screen tiles it covers entirely; move those.
          boolean covered = x0 >= x && y0 >= y && x0 + TILE <= x + w && y0 + TILE <= y + h;
          Bitmap t = tiles[i];
          if (t != null) {
            if (covered && t.getWidth() == TILE && t.getHeight() == TILE) {
              layerTiles.put(key(col, row), t);
            } else {
              Bitmap b = spareTile();
              new Canvas(b).drawBitmap(t, 0, 0, copy);
              layerTiles.put(key(col, row), b);
            }
          } else if (colors[i] != 0) {
            layerColors.put(key(col, row), colors[i]);
          }
          if (covered) {
            tiles[i] = null;
            colors[i] = 0;
          }
        }
      }
    }

    // Writes the layer back into screen tiles, so another rectangle can scroll.
    void flattenLayer() {
      if (!layer) return;
      for (int row = layerY / TILE; row <= (layerY + layerH - 1) / TILE; row++) {
        for (int col = layerX / TILE; col <= (layerX + layerW - 1) / TILE; col++) {
          int x0 = col * TILE, y0 = row * TILE;
          int left = Math.max(layerX, x0), top = Math.max(layerY, y0);
          int right = Math.min(layerX + layerW, x0 + TILE), bottom = Math.min(layerY + layerH, y0 + TILE);
          int i = row * cols + col;
          int solid = solidLayer(col, top - layerOffset, bottom - layerOffset);
          if (solid != 0 && col < cols && i < Math.min(visibleTiles, tiles.length)
              && left == x0 && top == y0 && right == Math.min(x0 + TILE, getWidth())
              && bottom == Math.min(y0 + TILE, getHeight())) {
            // A covered screen tile showing one color needs no bitmap.
            free(tiles[i]);
            tiles[i] = null;
            colors[i] = solid;
            continue;
          }
          Bitmap dst = tile(col, row, left - x0, top - y0, right - left, bottom - top, 0);
          if (dst == null) continue;
          Canvas c = new Canvas(dst);
          c.clipRect(left - x0, top - y0, right - x0, bottom - y0);
          drawLayer(c, copy, -x0, layerOffset - y0, left, top - layerOffset, right, bottom - layerOffset);
        }
      }
      dropLayer();
    }

    // solidLayer returns the color filling a layer column between layer rows
    // top and bottom, or zero when any of it holds pixels.
    int solidLayer(int col, int top, int bottom) {
      int color = 0;
      for (int row = Math.floorDiv(top, TILE); row * TILE < bottom; row++) {
        Integer c = layerColors.get(key(col, row));
        if (c == null || layerTiles.containsKey(key(col, row)) || (color != 0 && c != color)) return 0;
        color = c;
      }
      return color;
    }

    // Draws layer tiles overlapping the layer-space rectangle, shifted by dx, dy.
    void drawLayer(Canvas c, Paint p, int dx, int dy, int left, int top, int right, int bottom) {
      for (int row = Math.floorDiv(top, TILE); row * TILE < bottom; row++) {
        for (int col = Math.floorDiv(left, TILE); col * TILE < right; col++) {
          long k = key(col, row);
          Bitmap b = layerTiles.get(k);
          if (b != null) {
            c.drawBitmap(b, col * TILE + dx, row * TILE + dy, p);
          } else {
            Integer color = layerColors.get(k);
            if (color != null) {
              solidPaint.setColor(color);
              c.drawRect(
                  col * TILE + dx, row * TILE + dy, (col + 1) * TILE + dx, (row + 1) * TILE + dy, solidPaint);
            }
          }
        }
      }
    }

    void dropLayer() {
      for (Bitmap b : layerTiles.values()) recycle(b);
      layerTiles.clear();
      layerColors.clear();
      for (Bitmap b : spare) free(b);
      spare.clear();
      layer = false;
    }

    Bitmap tile(int col, int row, int x, int y, int w, int h, int color) {
      int i = row * cols + col;
      if (col < 0 || col >= cols || row < 0 || i >= visibleTiles) return null;
      if (tiles.length < visibleTiles) {
        tiles = Arrays.copyOf(tiles, visibleTiles);
        colors = Arrays.copyOf(colors, visibleTiles);
      }
      Bitmap tile = tiles[i];
      int width = Math.min(TILE, getWidth() - col * TILE);
      int height = Math.min(TILE, getHeight() - row * TILE);
      boolean wholeTile = x == 0 && y == 0 && w == width && h == height;
      boolean matchingSolid = tile == null && (colors[i] == 0 || colors[i] == color);
      if (color != 0 && (wholeTile || matchingSolid)) {
        free(tile);
        tiles[i] = null;
        colors[i] = color;
        return null;
      }
      // Reuse tiles across keyboard and inset animations. Expand only the
      // affected edge or a newly visible row.
      if (tile == null || tile.getWidth() < width || tile.getHeight() < height) {
        free(tile);
        tile = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888);
        tile.setDensity(Bitmap.DENSITY_NONE);
        if (colors[i] != 0) tile.eraseColor(colors[i]);
        colors[i] = 0;
        tiles[i] = tile;
      }
      return tile;
    }

    @Override
    protected void onDraw(Canvas canvas) {
      byte[] reply =
          frame(
              this,
              getWidth(),
              getHeight(),
              getResources().getDisplayMetrics().density,
              reset,
              access.frameState());
      reset = false;
      if (reply != null) {
        try {
          apply(new JSONObject(new String(reply, StandardCharsets.UTF_8)));
        } catch (JSONException ex) {
          throw new IllegalStateException(ex);
        }
      }
      for (int i = 0; i < Math.min(visibleTiles, tiles.length); i++) {
        int x = (i % cols) * TILE;
        int y = (i / cols) * TILE;
        if (tiles[i] != null) {
          canvas.drawBitmap(tiles[i], x, y, paint);
        } else if (colors[i] != 0) {
          solidPaint.setColor(colors[i]);
          canvas.drawRect(
              x, y, Math.min(x + TILE, getWidth()), Math.min(y + TILE, getHeight()), solidPaint);
        }
      }
      if (layer) {
        canvas.save();
        canvas.clipRect(layerX, layerY, layerX + layerW, layerY + layerH);
        drawLayer(
            canvas,
            paint,
            0,
            layerOffset,
            layerX,
            layerY - layerOffset,
            layerX + layerW,
            layerY + layerH - layerOffset);
        canvas.restore();
      }
    }

    void apply(JSONObject state) throws JSONException {
      if (state.has("Title")) app.setTitle(state.getString("Title"));
      if (state.has("Input")) app.editor.update(state.getJSONObject("Input"));
      if (state.has("Access")) access.update(state.optJSONArray("Access"));
      ClipboardManager cb = (ClipboardManager) app.getSystemService(CLIPBOARD_SERVICE);
      if (state.has("Copy")) cb.setPrimaryClip(ClipData.newPlainText("", state.getString("Copy")));
      if (state.optBoolean("Paste")) {
        ClipData clip = cb.getPrimaryClip();
        if (clip != null && clip.getItemCount() > 0) {
          CharSequence text = clip.getItemAt(0).getText();
          if (text != null) event(2, bytes(text.toString()), 0, 0);
        }
      }
      if (state.optBoolean("Finish")) app.finish();
    }

    @Override
    public AccessibilityNodeProvider getAccessibilityNodeProvider() {
      return access;
    }

    @Override
    public boolean dispatchHoverEvent(MotionEvent e) {
      return access.hover(e) || super.dispatchHoverEvent(e);
    }

    void mouse(int kind, MotionEvent e, float dx, float dy) {
      int m = e.getMetaState();
      int flags =
          ((m & KeyEvent.META_SHIFT_ON) != 0 ? 1 : 0)
              | ((m & KeyEvent.META_CTRL_ON) != 0 ? 2 : 0)
              | ((m & KeyEvent.META_ALT_ON) != 0 ? 4 : 0)
              | ((m & KeyEvent.META_META_ON) != 0 ? 8 : 0);
      pointer(kind, e.getX(), e.getY(), dx, dy, flags);
    }

    @Override
    public boolean onGenericMotionEvent(MotionEvent e) {
      if (e.getActionMasked() == MotionEvent.ACTION_SCROLL) {
        float step = 48 * getResources().getDisplayMetrics().density;
        mouse(
            4,
            e,
            -step * e.getAxisValue(MotionEvent.AXIS_HSCROLL),
            -step * e.getAxisValue(MotionEvent.AXIS_VSCROLL));
        return true;
      }
      if (e.getActionMasked() == MotionEvent.ACTION_HOVER_MOVE) {
        mouse(1, e, 0, 0);
        return true;
      }
      return super.onGenericMotionEvent(e);
    }

    @Override
    public boolean onTouchEvent(MotionEvent e) {
      if (e.isFromSource(InputDevice.SOURCE_MOUSE)) {
        switch (e.getActionMasked()) {
          case MotionEvent.ACTION_DOWN:
            mouse(0, e, 0, 0);
            return true;
          case MotionEvent.ACTION_MOVE:
            mouse(1, e, 0, 0);
            return true;
          case MotionEvent.ACTION_UP:
            mouse(2, e, 0, 0);
            return true;
          case MotionEvent.ACTION_CANCEL:
            mouse(3, e, 0, 0);
            return true;
        }
      }
      int action = e.getActionMasked(), i = e.getActionIndex();
      if (action == MotionEvent.ACTION_DOWN) {
        pointer = e.getPointerId(0);
        touch(0, e.getX(), e.getY());
        return true;
      }
      if (action == MotionEvent.ACTION_CANCEL) {
        if (pointer != -1) touch(3, 0, 0);
        pointer = -1;
        return true;
      }
      if (action == MotionEvent.ACTION_MOVE) {
        i = e.findPointerIndex(pointer);
        if (i >= 0) touch(1, e.getX(i), e.getY(i));
      }
      if ((action == MotionEvent.ACTION_UP || action == MotionEvent.ACTION_POINTER_UP)
          && pointer == e.getPointerId(i)) {
        touch(2, e.getX(i), e.getY(i));
        pointer = -1;
      }
      return true;
    }
  }

  @Override
  public boolean dispatchKeyEvent(KeyEvent e) {
    int code = e.getKeyCode();
    if (code == KeyEvent.KEYCODE_BACK
        || code == KeyEvent.KEYCODE_VOLUME_UP
        || code == KeyEvent.KEYCODE_VOLUME_DOWN) return super.dispatchKeyEvent(e);
    boolean shortcut = e.isCtrlPressed() || e.isMetaPressed();
    String key;
    switch (code) {
      case KeyEvent.KEYCODE_TAB:
        key = "Tab";
        break;
      case KeyEvent.KEYCODE_ENTER:
      case KeyEvent.KEYCODE_NUMPAD_ENTER:
        key = "Enter";
        break;
      case KeyEvent.KEYCODE_ESCAPE:
        key = "Escape";
        break;
      case KeyEvent.KEYCODE_DEL:
        key = "Backspace";
        break;
      case KeyEvent.KEYCODE_FORWARD_DEL:
        key = "Delete";
        break;
      case KeyEvent.KEYCODE_DPAD_LEFT:
        key = "ArrowLeft";
        break;
      case KeyEvent.KEYCODE_DPAD_RIGHT:
        key = "ArrowRight";
        break;
      case KeyEvent.KEYCODE_DPAD_UP:
        key = "ArrowUp";
        break;
      case KeyEvent.KEYCODE_DPAD_DOWN:
        key = "ArrowDown";
        break;
      case KeyEvent.KEYCODE_MOVE_HOME:
        key = "Home";
        break;
      case KeyEvent.KEYCODE_MOVE_END:
        key = "End";
        break;
      case KeyEvent.KEYCODE_PAGE_UP:
        key = "PageUp";
        break;
      case KeyEvent.KEYCODE_PAGE_DOWN:
        key = "PageDown";
        break;
      case KeyEvent.KEYCODE_SPACE:
        key = "Space";
        break;
      default:
        int c = e.getUnicodeChar(shortcut ? 0 : e.getMetaState());
        if (c < 32 || !Character.isValidCodePoint(c)) return super.dispatchKeyEvent(e);
        key = new String(Character.toChars(c));
    }
    if (editor.active
        && !shortcut
        && !key.equals("Tab")
        && !key.equals("Escape")
        && !key.equals("Enter")) return super.dispatchKeyEvent(e);
    if (e.getAction() != KeyEvent.ACTION_DOWN && e.getAction() != KeyEvent.ACTION_UP)
      return super.dispatchKeyEvent(e);
    int flags =
        (e.isShiftPressed() ? 1 : 0)
            | (e.isCtrlPressed() ? 2 : 0)
            | (e.isAltPressed() ? 4 : 0)
            | (e.isMetaPressed() ? 8 : 0);
    event(e.getAction() == KeyEvent.ACTION_DOWN ? 0 : 1, bytes(key), flags, 0);
    return true;
  }
}
