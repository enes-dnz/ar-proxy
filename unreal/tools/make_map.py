"""Unreal EDITÖRÜ İÇİNDE çalışır (tıklamadan): /Game/Maps/ARMap haritasını kurar ve kaydeder, sonra editörü kapatır.
  UnrealEditor <Proje>.uproject -ExecutePythonScript=<bu dosya> -nosplash -log
İçerik: DirectionalLight, SkyLight, AARRenderServerActor (Port=AR_RENDER_PORT, Use Calibration Box açık).
Sonuç dosyası: AR_MAP_RESULT ortam değişkeni (OK ya da hata metni). DENENMEDİ: Unreal Python API adları sürümler arası değişebilir.
Gerekli: Edit > Plugins > "Python Editor Script Plugin" etkin (UE5'te varsayılan) ve ARRenderServer eklentisi derlenmiş."""
import os
import traceback

import unreal

MAP = "/Game/Maps/ARMap"
PORT = int(os.environ.get("AR_RENDER_PORT", "7100"))
RESULT = os.environ.get("AR_MAP_RESULT", "")


def log(msg):
    unreal.log("[ar-map] " + msg)


def set_prop(obj, names, value):
    last = None
    for n in names:  # Python'da bool özellikler 'b' öneksiz görünür; ikisini de dene
        try:
            obj.set_editor_property(n, value)
            return
        except Exception as e:  # noqa: BLE001
            last = e
    raise RuntimeError(f"özellik ayarlanamadı {names}: {last}")


def build():
    levels = unreal.get_editor_subsystem(unreal.LevelEditorSubsystem)
    actors = unreal.get_editor_subsystem(unreal.EditorActorSubsystem)
    if not levels.new_level(MAP):
        raise RuntimeError(f"new_level({MAP}) başarısız")
    actors.spawn_actor_from_class(unreal.DirectionalLight, unreal.Vector(0, 0, 500), unreal.Rotator(0, -45, 30))
    actors.spawn_actor_from_class(unreal.SkyLight, unreal.Vector(0, 0, 600))
    cls = unreal.load_class(None, "/Script/ARRenderServer.ARRenderServerActor")
    if cls is None:
        raise RuntimeError("ARRenderServerActor sınıfı yok: eklenti derlenmemiş/etkin değil")
    srv = actors.spawn_actor_from_class(cls, unreal.Vector(0, 0, 300))
    if srv is None:
        raise RuntimeError("AR Render Server aktörü oluşturulamadı")
    set_prop(srv, ("port", "Port"), PORT)
    set_prop(srv, ("use_calibration_box", "b_use_calibration_box", "bUseCalibrationBox"), True)
    if not levels.save_current_level():
        raise RuntimeError("save_current_level başarısız")
    log(f"harita kaydedildi: {MAP}")


def main():
    msg = "OK"
    try:
        build()
    except Exception:  # noqa: BLE001
        msg = traceback.format_exc()
        unreal.log_error("[ar-map] " + msg)
    if RESULT:
        with open(RESULT, "w", encoding="utf-8") as f:
            f.write(msg)
    unreal.SystemLibrary.execute_console_command(None, "QUIT_EDITOR")


main()
