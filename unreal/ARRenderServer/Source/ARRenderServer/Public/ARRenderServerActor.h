// AR-RS/1 render sunucusu (docs/RENDER_PROTOCOL.md). DERLENMEDI/DENENMEDI ISKELET: derleme hatalarini ar-proxy deposuna bildir.
// Bu aktoru haritaya koy; worker (tools/arworker) TCP ile baglanip her karede kamera pozunu yollar, bu aktor
// SceneCapture ile sahneyi (yalnizca arac) render edip seffaf zeminli BGRA kareyi geri gonderir.
#pragma once

#include "CoreMinimal.h"
#include "GameFramework/Actor.h"
#include "ARRenderServerActor.generated.h"

class USceneCaptureComponent2D;
class UTextureRenderTarget2D;
class AStaticMeshActor;
class FRunnableThread;
class FARServerRunnable;
struct FARClientConn;

UCLASS()
class ARRENDERSERVER_API AARRenderServerActor : public AActor
{
	GENERATED_BODY()

public:
	AARRenderServerActor();

	/** Dinlenen TCP portu (worker: AR_RENDERER=tcp:HOST:PORT). */
	UPROPERTY(EditAnywhere, Category = "AR")
	int32 Port = 7100;

	/** Gercek arac aktoru. Pivot'u arac tabaninin ortasinda olmali (HELLO.vehicle.ground_cm'e yerlestirilir). */
	UPROPERTY(EditAnywhere, Category = "AR")
	AActor* VehicleActor = nullptr;

	/** Dogrulama modu: arac yerine scene.json boyutlarinda kup (render_probe.py ile IoU karsilastirmasi icin). */
	UPROPERTY(EditAnywhere, Category = "AR")
	bool bUseCalibrationBox = false;

	/** ReadPixels cikisindaki RGB zaten alfa ile carpilmis mi? Kenarlarda koyu hale varsa/aydinlik varsa degistir. */
	UPROPERTY(EditAnywhere, Category = "AR")
	bool bOutputIsPremultiplied = false;

	/** Manuel pozlama sapmasi (EV). Otomatik pozlama kapali: kareden kareye parlaklik degismesin. */
	UPROPERTY(EditAnywhere, Category = "AR")
	float ExposureBias = 0.0f;

	UPROPERTY(VisibleAnywhere, Category = "AR")
	USceneCaptureComponent2D* Capture = nullptr;

	// --- Oyun thread'inde calisir (sunucu thread'i AsyncTask ile cagirir) ---
	void HandleHello_GameThread(const FString& Json, TSharedPtr<FARClientConn, ESPMode::ThreadSafe> Conn);
	void HandleFrame_GameThread(uint32 Id, FVector Pos, FVector Fwd, FVector Right, FVector Up, TSharedPtr<FARClientConn, ESPMode::ThreadSafe> Conn);

protected:
	virtual void BeginPlay() override;
	virtual void EndPlay(const EEndPlayReason::Type EndPlayReason) override;

private:
	void SetupTarget(int32 W, int32 H, float FovH);
	void PlaceVehicle(const FVector& GroundCm, const FVector& CenterCm, float YawDeg, float LengthM, float WidthM, float HeightM);

	UPROPERTY(Transient)
	UTextureRenderTarget2D* RT = nullptr;

	UPROPERTY(Transient)
	AActor* CalibBox = nullptr;

	FARServerRunnable* Runnable = nullptr;
	FRunnableThread* Thread = nullptr;
};
