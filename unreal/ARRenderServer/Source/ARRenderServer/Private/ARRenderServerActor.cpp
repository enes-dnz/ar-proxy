// DERLENMEDI/DENENMEDI ISKELET (Unreal 5.x varsayimi). Protokol: docs/RENDER_PROTOCOL.md.
#include "ARRenderServerActor.h"

#include "Async/Async.h"
#include "Components/SceneCaptureComponent2D.h"
#include "Components/StaticMeshComponent.h"
#include "Dom/JsonObject.h"
#include "Engine/StaticMesh.h"
#include "Engine/StaticMeshActor.h"
#include "Engine/TextureRenderTarget2D.h"
#include "Engine/World.h"
#include "HAL/PlatformProcess.h"
#include "HAL/Runnable.h"
#include "HAL/RunnableThread.h"
#include "Interfaces/IPv4/IPv4Address.h"
#include "Interfaces/IPv4/IPv4Endpoint.h"
#include "Serialization/JsonReader.h"
#include "Serialization/JsonSerializer.h"
#include "SocketSubsystem.h"
#include "Sockets.h"
#include "TextureResource.h"

DEFINE_LOG_CATEGORY_STATIC(LogARRS, Log, All);

namespace
{
	enum : uint8 { T_HELLO = 1, T_READY = 2, T_FRAME_REQ = 3, T_FRAME_RESP = 4, T_ERROR = 5 };

	// Tum cok baytli degerler big-endian (protokol).
	uint32 ReadU32(const uint8* P) { return (uint32(P[0]) << 24) | (uint32(P[1]) << 16) | (uint32(P[2]) << 8) | uint32(P[3]); }
	float ReadF32(const uint8* P) { const uint32 U = ReadU32(P); float F; FMemory::Memcpy(&F, &U, 4); return F; }
	void WriteU32(TArray<uint8>& B, uint32 V) { B.Add(V >> 24); B.Add(V >> 16); B.Add(V >> 8); B.Add(V); }
	void WriteU16(TArray<uint8>& B, uint16 V) { B.Add(V >> 8); B.Add(V); }
}

/** Bir istemci baglantisi. Game thread cevap yazarken sunucu thread'i soketi kapatabilir: bAlive + kilit korur. */
struct FARClientConn
{
	FSocket* Socket = nullptr;
	FCriticalSection Lock;
	bool bAlive = true;

	bool SendAll(const uint8* Data, int32 Len)
	{
		int32 Sent = 0;
		while (Sent < Len)
		{
			int32 N = 0;
			if (!Socket->Send(Data + Sent, Len - Sent, N) || N <= 0) { return false; }
			Sent += N;
		}
		return true;
	}

	bool Send(uint8 Type, const TArray<uint8>& Body)
	{
		FScopeLock L(&Lock);
		if (!bAlive) { return false; }
		TArray<uint8> Hdr;
		WriteU32(Hdr, 1 + Body.Num());
		Hdr.Add(Type);
		if (!SendAll(Hdr.GetData(), Hdr.Num()) || !SendAll(Body.GetData(), Body.Num())) { bAlive = false; return false; }
		return true;
	}

	void SendJson(uint8 Type, const FString& Json)
	{
		FTCHARToUTF8 U(*Json);
		TArray<uint8> B;
		B.Append((const uint8*)U.Get(), U.Length());
		Send(Type, B);
	}
};

/** TCP dinleyici + istemci okuyucu. Tek istemci (bir worker oturumu) ayni anda. */
class FARServerRunnable : public FRunnable
{
public:
	FARServerRunnable(AARRenderServerActor* InOwner, int32 InPort) : Owner(InOwner), Port(InPort) {}

	virtual uint32 Run() override
	{
		ISocketSubsystem* SS = ISocketSubsystem::Get(PLATFORM_SOCKETSUBSYSTEM);
		FSocket* Listen = SS->CreateSocket(NAME_Stream, TEXT("ARRS-listen"), false);
		Listen->SetReuseAddr(true);
		const FIPv4Endpoint Ep(FIPv4Address::Any, Port);
		if (!Listen->Bind(*Ep.ToInternetAddr()) || !Listen->Listen(1))
		{
			UE_LOG(LogARRS, Error, TEXT("Port %d dinlenemiyor"), Port);
			SS->DestroySocket(Listen);
			return 1;
		}
		UE_LOG(LogARRS, Log, TEXT("AR-RS/1 dinleniyor: port %d"), Port);
		while (!bStop)
		{
			bool bPending = false;
			if (Listen->HasPendingConnection(bPending) && bPending)
			{
				if (FSocket* C = Listen->Accept(TEXT("ARRS-client"))) { Serve(SS, C); }
			}
			else
			{
				FPlatformProcess::Sleep(0.05f);
			}
		}
		SS->DestroySocket(Listen);
		return 0;
	}

	virtual void Stop() override { bStop = true; }

private:
	bool RecvAll(FSocket* S, uint8* Buf, int32 N)
	{
		int32 Got = 0;
		while (Got < N)
		{
			if (bStop) { return false; }
			if (!S->Wait(ESocketWaitConditions::WaitForRead, FTimespan::FromMilliseconds(200))) { continue; }
			int32 Read = 0;
			if (!S->Recv(Buf + Got, N - Got, Read) || Read <= 0) { return false; }
			Got += Read;
		}
		return true;
	}

	void Serve(ISocketSubsystem* SS, FSocket* C)
	{
		C->SetNoDelay(true);
		TSharedPtr<FARClientConn, ESPMode::ThreadSafe> Conn = MakeShared<FARClientConn, ESPMode::ThreadSafe>();
		Conn->Socket = C;
		TWeakObjectPtr<AARRenderServerActor> W = Owner;
		while (!bStop)
		{
			uint8 H[4];
			if (!RecvAll(C, H, 4)) { break; }
			const uint32 N = ReadU32(H);
			if (N < 1 || N > (64u << 20)) { break; }
			TArray<uint8> Msg;
			Msg.SetNumUninitialized(N);
			if (!RecvAll(C, Msg.GetData(), N)) { break; }
			const uint8 Type = Msg[0];
			const uint8* Body = Msg.GetData() + 1;
			const int32 BodyLen = N - 1;

			if (Type == T_HELLO)
			{
				FUTF8ToTCHAR Conv((const ANSICHAR*)Body, BodyLen);
				FString Json(Conv.Length(), Conv.Get());
				AsyncTask(ENamedThreads::GameThread, [W, Json, Conn]() { if (AARRenderServerActor* A = W.Get()) { A->HandleHello_GameThread(Json, Conn); } });
			}
			else if (Type == T_FRAME_REQ && BodyLen == 4 + 1 + 12 * 4)
			{
				const uint32 Id = ReadU32(Body);
				float F[12];
				for (int32 i = 0; i < 12; ++i) { F[i] = ReadF32(Body + 5 + 4 * i); }
				const FVector Pos(F[0], F[1], F[2]), Fwd(F[3], F[4], F[5]), Right(F[6], F[7], F[8]), Up(F[9], F[10], F[11]);
				AsyncTask(ENamedThreads::GameThread, [W, Id, Pos, Fwd, Right, Up, Conn]() { if (AARRenderServerActor* A = W.Get()) { A->HandleFrame_GameThread(Id, Pos, Fwd, Right, Up, Conn); } });
			}
		}
		{
			FScopeLock L(&Conn->Lock);
			Conn->bAlive = false;
		}
		SS->DestroySocket(C);
	}

	TWeakObjectPtr<AARRenderServerActor> Owner;
	int32 Port;
	FThreadSafeBool bStop;
};

AARRenderServerActor::AARRenderServerActor()
{
	PrimaryActorTick.bCanEverTick = false;
	Capture = CreateDefaultSubobject<USceneCaptureComponent2D>(TEXT("Capture"));
	SetRootComponent(Capture);
	Capture->bCaptureEveryFrame = false;
	Capture->bCaptureOnMovement = false;
	Capture->CaptureSource = SCS_FinalColorLDR; // alfa icin Proje Ayarlari: r.PostProcessing.PropagateAlpha=2 (unreal/README.md)
	Capture->PrimitiveRenderMode = ESceneCapturePrimitiveRenderMode::PRM_UseShowOnlyList;
}

void AARRenderServerActor::BeginPlay()
{
	Super::BeginPlay();
	Runnable = new FARServerRunnable(this, Port);
	Thread = FRunnableThread::Create(Runnable, TEXT("ARRenderServer"));
}

void AARRenderServerActor::EndPlay(const EEndPlayReason::Type EndPlayReason)
{
	if (Runnable) { Runnable->Stop(); }
	if (Thread) { Thread->WaitForCompletion(); delete Thread; Thread = nullptr; }
	delete Runnable;
	Runnable = nullptr;
	Super::EndPlay(EndPlayReason);
}

void AARRenderServerActor::SetupTarget(int32 W, int32 H, float FovH)
{
	if (!RT || RT->SizeX != W || RT->SizeY != H)
	{
		RT = NewObject<UTextureRenderTarget2D>(this);
		RT->RenderTargetFormat = RTF_RGBA8;
		RT->ClearColor = FLinearColor(0, 0, 0, 0);
		RT->bAutoGenerateMips = false;
		RT->InitAutoFormat(W, H);
		RT->UpdateResourceImmediate(true);
	}
	Capture->TextureTarget = RT;
	Capture->FOVAngle = FovH; // SceneCapture2D'de yatay FOV (RT en/boy orani ile)
	Capture->ShowFlags.SetAtmosphere(false);
	Capture->ShowFlags.SetFog(false);
	FPostProcessSettings& PP = Capture->PostProcessSettings;
	PP.bOverride_AutoExposureMethod = true;
	PP.AutoExposureMethod = EAutoExposureMethod::AEM_Manual;
	PP.bOverride_AutoExposureBias = true;
	PP.AutoExposureBias = ExposureBias;
	PP.bOverride_BloomIntensity = true;
	PP.BloomIntensity = 0.0f;
	PP.bOverride_VignetteIntensity = true;
	PP.VignetteIntensity = 0.0f;
}

void AARRenderServerActor::PlaceVehicle(const FVector& GroundCm, const FVector& CenterCm, float YawDeg, float LengthM, float WidthM, float HeightM)
{
	AActor* Target = VehicleActor;
	if (!Target && bUseCalibrationBox && GetWorld())
	{
		if (!CalibBox)
		{
			AStaticMeshActor* A = GetWorld()->SpawnActor<AStaticMeshActor>(FVector::ZeroVector, FRotator::ZeroRotator);
			if (A)
			{
				A->GetStaticMeshComponent()->SetMobility(EComponentMobility::Movable);
				A->GetStaticMeshComponent()->SetStaticMesh(LoadObject<UStaticMesh>(nullptr, TEXT("/Engine/BasicShapes/Cube.Cube")));
				CalibBox = A;
			}
		}
		Target = CalibBox;
		if (Target) // Engine kupu 100 cm ve pivotu merkezde
		{
			Target->SetActorLocationAndRotation(CenterCm, FRotator(0.f, YawDeg, 0.f));
			Target->SetActorScale3D(FVector(LengthM, WidthM, HeightM));
		}
	}
	else if (Target)
	{
		Target->SetActorLocationAndRotation(GroundCm, FRotator(0.f, YawDeg, 0.f));
	}
	Capture->ShowOnlyActors.Reset();
	if (Target) { Capture->ShowOnlyActors.Add(Target); }
}

void AARRenderServerActor::HandleHello_GameThread(const FString& Json, TSharedPtr<FARClientConn, ESPMode::ThreadSafe> Conn)
{
	TSharedPtr<FJsonObject> Obj;
	if (!FJsonSerializer::Deserialize(TJsonReaderFactory<>::Create(Json), Obj) || !Obj.IsValid())
	{
		Conn->SendJson(T_ERROR, TEXT("{\"msg\":\"HELLO JSON okunamadi\"}"));
		return;
	}
	const int32 W = Obj->GetIntegerField(TEXT("width"));
	const int32 H = Obj->GetIntegerField(TEXT("height"));
	SetupTarget(W, H, float(Obj->GetNumberField(TEXT("fov_h_deg"))));

	const TSharedPtr<FJsonObject>* Veh = nullptr;
	if (Obj->TryGetObjectField(TEXT("vehicle"), Veh) && Veh)
	{
		auto Vec = [&](const TCHAR* Name) {
			const TArray<TSharedPtr<FJsonValue>>& A = (*Veh)->GetArrayField(Name);
			return FVector(A[0]->AsNumber(), A[1]->AsNumber(), A[2]->AsNumber());
		};
		PlaceVehicle(Vec(TEXT("ground_cm")), Vec(TEXT("center_cm")), float((*Veh)->GetNumberField(TEXT("yaw_deg"))),
			float((*Veh)->GetNumberField(TEXT("length_m"))), float((*Veh)->GetNumberField(TEXT("width_m"))), float((*Veh)->GetNumberField(TEXT("height_m"))));
	}
	Conn->SendJson(T_READY, TEXT("{\"proto\":1,\"engine\":\"unreal\",\"accepts_resize\":false}"));
}

void AARRenderServerActor::HandleFrame_GameThread(uint32 Id, FVector Pos, FVector Fwd, FVector Right, FVector Up, TSharedPtr<FARClientConn, ESPMode::ThreadSafe> Conn)
{
	if (!RT) { return; }
	// Worker ileri/sag/yukari'yi Unreal (sol-elli, Z yukari, cm) cercevesinde gonderir; sag vektor yalnizca dogrulama icindir.
	Capture->SetWorldLocationAndRotation(Pos, FRotationMatrix::MakeFromXZ(Fwd, Up).Rotator());
	Capture->CaptureScene();
	FTextureRenderTargetResource* Res = RT->GameThread_GetRenderTargetResource();
	TArray<FColor> Pix;
	Pix.SetNumUninitialized(RT->SizeX * RT->SizeY);
	if (!Res || !Res->ReadPixels(Pix)) // ReadPixels GPU'yu bekler (bloklar): v1 sadelik; async geri okuma sonraki iyilestirme
	{
		Conn->SendJson(T_ERROR, TEXT("{\"msg\":\"ReadPixels basarisiz\"}"));
		return;
	}
	TArray<uint8> Body;
	Body.Reserve(9 + Pix.Num() * 4);
	WriteU32(Body, Id);
	Body.Add(bOutputIsPremultiplied ? 1 : 0);
	WriteU16(Body, uint16(RT->SizeX));
	WriteU16(Body, uint16(RT->SizeY));
	Body.Append(reinterpret_cast<const uint8*>(Pix.GetData()), Pix.Num() * 4); // FColor bellekte B,G,R,A: protokol BGRA
	Conn->Send(T_FRAME_RESP, Body);
}
