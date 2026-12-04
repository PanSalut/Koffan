# Yuzu pour Android

L’application Android affiche l’interface de votre serveur Yuzu. Après une première connexion, la WebView ouvre les pages de courses mises en cache par Yuzu et l’interface lit les données locales. La file d’attente des courses est enregistrée dans le stockage privé Android. WorkManager l’envoie à l’API Yuzu quand une connexion est disponible, même quand l’écran de l’application est fermé. Le serveur reconnaît les identifiants des opérations déjà reçues.

## Installation

1. Déployez le serveur depuis les sources qui accompagnent l’APK. Les deux scripts web dans `static/` contiennent l’adaptateur Android. Un serveur Yuzu 1.0.5 d’origine doit recevoir cette mise à jour.
2. Installez l’APK de test sur un appareil sous Android 8 ou ultérieur avec Android System WebView à jour.
3. Ouvrez Yuzu, saisissez l’adresse HTTPS de votre serveur à sa racine, puis connectez-vous. Ouvrez une liste en ligne pour préparer le premier accès hors ligne.

Android choisit le moment d’exécution en arrière-plan. Un arrêt forcé via les paramètres Android suspend le travail jusqu’à la prochaine ouverture. Si la session Yuzu expire, reconnectez-vous au même compte et au même espace pour reprendre les envois. Synchronisez vos opérations avant de changer de compte ou d’espace.

## Compiler

Ouvrez le dossier `android` dans Android Studio, ou utilisez le wrapper Gradle avec un JDK 17 et le SDK Android 35. Sous Windows, exécutez `.\gradlew.bat :app:assembleDebug :app:testDebugUnitTest`. L’APK se trouve dans `app/build/outputs/apk/debug/`.

## Tester sur un téléphone

1. Ouvrez une liste en ligne sur Android et le même espace dans un navigateur sur un autre appareil.
2. Activez le mode avion et ajoutez un produit dont le nom est unique. Vérifiez que le produit apparaît sur le téléphone. Vous pouvez aussi cocher un produit existant.
3. Quittez Yuzu normalement, rétablissez le réseau depuis les réglages rapides puis verrouillez le téléphone. Laissez Yuzu en arrière-plan.
4. Attendez l’envoi et vérifiez sur l’autre appareil que le produit apparaît une seule fois ou que la case a changé. Rouvrez l’application Android et vérifiez que les modifications ne sont plus en attente.
